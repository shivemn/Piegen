// Package checkout pays a Razorpay Payment Link the way a customer would:
// it opens the link in headless Chrome, works through Razorpay's checkout
// and answers Razorpay's test-mode bank page. It exists because the
// server-to-server payment API is enabled per account, on request; this
// needs nothing but test keys and Chrome.
//
// Test-mode checkout on a desktop offers UPI only as a QR code, which no
// test payer can scan, so the payer uses test netbanking: Razorpay's demo
// bank page, with a Success and a Failure button. The gateway still
// receives, captures and refunds a real Razorpay payment.
package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Payer opens Payment Links in headless Chrome and pays them.
type Payer struct {
	Chrome  string // path to Chrome or Edge; default: PIEGEN_CHROME, then the usual install paths
	Contact string // the payer's test mobile number (default 9000090000)
	Bank    string // the test bank's label in checkout (default BOB)
	Visible bool   // show the browser window, to watch it work
	Log     *slog.Logger
}

// Pay pays the link at linkURL. vpa is the test payer: failure@razorpay
// presses Failure on the bank page, anything else Success. Pay returns
// once the bank page has been answered and Razorpay has taken the result.
func (p *Payer) Pay(ctx context.Context, linkURL, vpa string) error {
	exe, err := p.chrome()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "piegen-checkout-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	args := []string{"--remote-debugging-port=0", "--user-data-dir=" + dir, "--no-first-run",
		"--no-default-browser-check", "--disable-background-networking", "--disable-sync", "--disable-popup-blocking",
		"--window-size=1280,900", "about:blank"}
	if !p.Visible {
		args = append([]string{"--headless=new"}, args...)
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		args = append([]string{"--no-sandbox"}, args...) // Chrome refuses root otherwise
	}
	bctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(bctx, exe, args...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("checkout: start %s: %w", exe, err)
	}
	defer func() { _ = cmd.Wait() }()
	defer stop()

	ws, err := devtoolsURL(ctx, dir)
	if err != nil {
		return err
	}
	c, err := dialCDP(ctx, ws)
	if err != nil {
		return err
	}
	defer c.Close()

	if err := c.call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
		return err
	}
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": linkURL}, &created); err != nil {
		return err
	}
	return p.drive(ctx, c, vpa == "failure@razorpay")
}

// drive works through every page and frame until the bank page has been
// answered. Each round, it runs step.js in each target; the script looks
// at its document, does the next thing it sees to do, and reports.
func (p *Payer) drive(ctx context.Context, c *cdp, fail bool) error {
	sessions := map[string]string{} // target id -> session id

	last := ""
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("checkout: gave up (last step %q): %w", last, ctx.Err())
		case <-time.After(400 * time.Millisecond):
		}
		var ts struct {
			TargetInfos []struct {
				TargetID, Type, URL string
			} `json:"targetInfos"`
		}
		if err := c.call(ctx, "", "Target.getTargets", nil, &ts); err != nil {
			return err
		}
		for _, t := range ts.TargetInfos {
			if t.Type != "page" && t.Type != "iframe" {
				continue
			}
			s, ok := sessions[t.TargetID]
			if !ok {
				var at struct {
					SessionID string `json:"sessionId"`
				}
				if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": t.TargetID, "flatten": true}, &at); err != nil {
					p.log().Debug("checkout attach failed", "url", redact(t.URL), "err", err)
					continue // gone already
				}
				s, sessions[t.TargetID] = at.SessionID, at.SessionID
			}
			var res struct {
				Result struct {
					Value string `json:"value"`
				} `json:"result"`
			}
			expr := strings.Replace(stepJS, "__ARGS__", p.args(fail), 1)
			if err := c.call(ctx, s, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &res); err != nil {
				p.log().Debug("checkout step failed", "url", redact(t.URL), "err", err)
				continue // navigating
			}
			step := res.Result.Value
			if step == "" || step == "idle" {
				continue
			}
			if parts := strings.Split(step, "|"); len(parts) == 3 { // click at x, y
				step = parts[0]
				x, _ := strconv.Atoi(parts[1])
				y, _ := strconv.Atoi(parts[2])
				for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
					if err := c.call(ctx, s, "Input.dispatchMouseEvent", map[string]any{"type": typ, "x": x, "y": y,
						"button": "left", "buttons": 1, "clickCount": 1}, nil); err != nil {
						return fmt.Errorf("checkout: %s: %w", step, err)
					}
				}
			}
			if step == "type:contact" {
				_ = c.call(ctx, s, "Input.insertText", map[string]any{"text": or(p.Contact, "9000090000")}, nil)
			}
			if step != last {
				p.log().Debug("checkout step", "step", step, "url", redact(t.URL))
				last = step
			}
			switch {
			case step == "bank:answered":
				// Do not drive the checkout again after answering the bank.
				// Allow the callback to complete, then let the caller poll
				// the provider for the authoritative payment state.
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(6 * time.Second):
					return nil
				}
			case step == "done:success" || step == "done:failure":
				return nil
			case strings.HasPrefix(step, "error:"):
				return errors.New("checkout: " + strings.TrimPrefix(step, "error:"))
			}
		}
	}
}

func (p *Payer) args(fail bool) string {
	b, _ := json.Marshal(map[string]any{"contact": or(p.Contact, "9000090000"), "bank": or(p.Bank, "BOB"), "fail": fail})
	return string(b)
}

func (p *Payer) chrome() (string, error) {
	cands := []string{p.Chrome, os.Getenv("PIEGEN_CHROME")}
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if d := os.Getenv(env); d != "" {
				cands = append(cands, filepath.Join(d, `Google\Chrome\Application\chrome.exe`),
					filepath.Join(d, `Microsoft\Edge\Application\msedge.exe`))
			}
		}
	case "darwin":
		cands = append(cands, "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge")
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "msedge"} {
		if path, err := exec.LookPath(name); err == nil {
			cands = append(cands, path)
		}
	}
	for _, c := range cands {
		if c == "" {
			continue
		}
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c, nil
		}
	}
	return "", errors.New("checkout: no Chrome or Edge found; set PIEGEN_CHROME to its path")
}

// devtoolsURL waits for Chrome to write the port it chose.
func devtoolsURL(ctx context.Context, dir string) (string, error) {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(filepath.Join(dir, "DevToolsActivePort"))
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(lines) == 2 {
				return "ws://127.0.0.1:" + strings.TrimSpace(lines[0]) + strings.TrimSpace(lines[1]), nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", errors.New("checkout: Chrome didn't open its DevTools port")
}

// redact drops query strings, which carry keys and tokens.
func redact(u string) string {
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		return u[:i]
	}
	return u
}

func (p *Payer) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
