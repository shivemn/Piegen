// Command piegen-logscan fails if a secret made it into a log.
//
//	piegen-logscan -env PIEGEN_WEBHOOK_SECRET,PIEGEN_RECEIPT_KEY gateway.log railsim.log
//
// It looks for two things: the exact values of the named environment
// variables (CI sets them to fresh canaries before starting the services),
// and secrets by shape: passwords in URLs, bearer tokens, private keys, API
// keys, and secret-named JSON fields that weren't redacted. It prints where
// each one is, never the secret itself, and exits 1 if it found any.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// Finding is one secret in one line.
type Finding struct {
	File string
	Line int
	What string
}

type pattern struct {
	what string
	re   *regexp.Regexp
}

var patterns = []pattern{
	{"a password in a URL", regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s:/@"]*:([^\s@/"]+)@`)},
	{"a bearer token", regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}`)},
	{"a private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"an OpenRouter or OpenAI key", regexp.MustCompile(`\bsk-(?:or-v1-)?[A-Za-z0-9]{16,}`)},
	{"a secret-named field", regexp.MustCompile(`(?i)"[a-z_]*(?:password|passwd|secret|token|private_key|api_key|signature|seed|pin)[a-z_]*"\s*:\s*"([^"]*)"`)},
}

// redacted values the services write in place of a secret
func redacted(v string) bool { return v == "" || v == "[redacted]" }

// Scan reads one log.
func Scan(name string, r io.Reader, canaries map[string]string) ([]Finding, error) {
	var out []Finding
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		for env, v := range canaries {
			if strings.Contains(line, v) {
				out = append(out, Finding{name, n, "the value of " + env})
			}
		}
		for _, p := range patterns {
			for _, m := range p.re.FindAllStringSubmatch(line, -1) {
				if len(m) > 1 && redacted(m[1]) {
					continue
				}
				out = append(out, Finding{name, n, p.what})
			}
		}
	}
	return out, sc.Err()
}

func main() {
	envs := flag.String("env", "", "comma-separated environment variables whose values must not appear")
	flag.Parse()
	canaries := map[string]string{}
	for _, e := range strings.Split(*envs, ",") {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		v := os.Getenv(e)
		if len(v) < 8 {
			fmt.Fprintf(os.Stderr, "piegen-logscan: %s is unset or too short to look for\n", e)
			os.Exit(2)
		}
		canaries[e] = v
	}
	if flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: piegen-logscan [-env A,B] file...")
		os.Exit(2)
	}
	var all []Finding
	lines := 0
	for _, path := range flag.Args() {
		f, err := os.Open(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "piegen-logscan:", err)
			os.Exit(2)
		}
		b, _ := io.ReadAll(f)
		f.Close()
		lines += strings.Count(string(b), "\n")
		fs, err := Scan(path, strings.NewReader(string(b)), canaries)
		if err != nil {
			fmt.Fprintln(os.Stderr, "piegen-logscan:", err)
			os.Exit(2)
		}
		all = append(all, fs...)
	}
	for _, f := range all {
		fmt.Printf("%s:%d: %s\n", f.File, f.Line, f.What)
	}
	if len(all) > 0 {
		fmt.Printf("%d secrets found in %d log lines\n", len(all), lines)
		os.Exit(1)
	}
	fmt.Printf("no secrets in %d log lines (%d canaries, %d patterns)\n", lines, len(canaries), len(patterns))
}
