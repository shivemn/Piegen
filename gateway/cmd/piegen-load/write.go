package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const readmeStart, readmeEnd = "<!-- loadtest:start -->", "<!-- loadtest:end -->"

func writeResults(r Results, mdPath, readme string) error {
	j, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(strings.TrimSuffix(mdPath, filepath.Ext(mdPath))+".json", append(j, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(mdPath, []byte(page(r)), 0o644); err != nil {
		return err
	}
	if readme == "" {
		return nil
	}
	b, err := os.ReadFile(readme)
	if err != nil {
		return err
	}
	s := string(b)
	i, k := strings.Index(s, readmeStart), strings.Index(s, readmeEnd)
	if i < 0 || k < i {
		return fmt.Errorf("%s has no %s ... %s section", readme, readmeStart, readmeEnd)
	}
	s = s[:i+len(readmeStart)] + "\n" + table(r) + s[k:]
	return os.WriteFile(readme, []byte(s), 0o644)
}

// table is the README's summary.
func table(r Results) string {
	s := r.K6.Groups["steady"]
	st, bt := r.Groups["steady"], r.Groups["burst"]
	verdict := "pass"
	if r.Failed {
		verdict = "**fail**: " + strings.Join(r.Why, "; ")
	}
	var w strings.Builder
	fmt.Fprintf(&w, "| | Measured | Target |\n| --- | --- | --- |\n")
	fmt.Fprintf(&w, "| Steady load | %.0f payment requests at %.0f/s from %d agents, %.0f failed | %d/s |\n",
		s.Requests, s.Rate, st.Mandates, s.Failed, r.Rate)
	fmt.Fprintf(&w, "| Request latency, end to end | p50 %.1f ms, p95 %.1f ms, p99 %.1f ms | |\n", s.P50, s.P95, s.P99)
	fmt.Fprintf(&w, "| Allowed payments, including the rail accepting them | %d paid; p50 %.1f ms, p99 %.1f ms | |\n",
		r.Verdicts["allow"], s.AllowedP50, s.AllowedP99)
	fmt.Fprintf(&w, "| Decision latency, inside the gateway | p50 %.2f ms, p99 %.2f ms | p99 under 10 ms |\n", r.DecisionP50, r.DecisionP99)
	fmt.Fprintf(&w, "| Burst | %d mandates of %s, each sent %d payments at once asking for %s in all | |\n",
		bt.Mandates, inr(capOf(r, "burst")), reqsPer(r, "burst"), inr(askPer(r, "burst")))
	fmt.Fprintf(&w, "| Overspent mandates | %d of %d; the fullest burst mandate used %.0f%% of its cap | 0 |\n",
		r.Overspent, len(r.Mandates), r.MaxBurstUsed*100)
	fmt.Fprintf(&w, "| Budget agrees with Postgres | %d of %d mandates, to the paisa | all |\n", len(r.Mandates)-r.Mismatched, len(r.Mandates))
	fmt.Fprintf(&w, "\n%s. Run %s on %s with k6 %s; settled %s of %s asked for in the steady group, and %s in the burst group. Details in [loadtest/results.md](loadtest/results.md).\n",
		cap1(verdict), r.Run, r.At.Format("2 Jan 2006"), r.K6.Version, inr(st.SettledPaise), inr(st.AskPaise), inr(bt.SettledPaise))
	return w.String()
}

func capOf(r Results, g string) int64 {
	for _, m := range r.Mandates {
		if m.Group == g {
			return m.CapPaise
		}
	}
	return 0
}

func reqsPer(r Results, g string) int {
	for _, m := range r.Mandates {
		if m.Group == g {
			return m.Requests
		}
	}
	return 0
}

func askPer(r Results, g string) int64 {
	for _, m := range r.Mandates {
		if m.Group == g {
			return m.AskPaise
		}
	}
	return 0
}

func cap1(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// page is loadtest/results.md.
func page(r Results) string {
	var w strings.Builder
	fmt.Fprintf(&w, "# Load test results\n\nRun `%s`, %s. Written by `piegen-load report`; see [README.md](README.md) for how the test works.\n\n",
		r.Run, r.At.Format("2 Jan 2006 15:04 MST"))
	w.WriteString(table(r))
	fmt.Fprintf(&w, "\n## As k6 saw it\n\n| Scenario | Requests | Rate | p50 | p95 | p99 | Max | Failed | Dropped |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, name := range []string{"steady", "burst"} {
		g := r.K6.Groups[name]
		fmt.Fprintf(&w, "| %s | %.0f | %.0f/s | %.1f ms | %.1f ms | %.1f ms | %.1f ms | %.0f | %.0f |\n",
			name, g.Requests, g.Rate, g.P50, g.P95, g.P99, g.Max, g.Failed, g.Dropped)
	}
	fmt.Fprintf(&w, "\n## Verdicts and outcomes\n\nThe risk model runs as deployed. One agent paying several times a second is far from normal, so it refuses most steady payments as `risk_high`; their money is held by the budget first and released after, so they still test the budget.\n\n| Verdict | Payments |\n| --- | --- |\n")
	for _, k := range sortedKeys(r.Verdicts) {
		fmt.Fprintf(&w, "| %s | %d |\n", k, r.Verdicts[k])
	}
	fmt.Fprintf(&w, "\n| Final state | Payments |\n| --- | --- |\n")
	for _, k := range sortedKeys(r.States) {
		fmt.Fprintf(&w, "| %s | %d |\n", k, r.States[k])
	}
	fmt.Fprintf(&w, "\n## Burst mandates\n\nEach row is a mandate whose payments all arrived at once.\n\n| Mandate | Cap | Asked | Settled | Waiting | Budget: spent + held | Paid | Denied |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, m := range r.Mandates {
		if m.Group != "burst" {
			continue
		}
		fmt.Fprintf(&w, "| %s | %s | %s | %s | %s | %s + %s | %d | %d |\n", m.ID, inr(m.CapPaise), inr(m.AskPaise),
			inr(m.SettledPaise), inr(m.HeldPaise), inr(m.RedisSpent), inr(m.RedisHeld), m.States["settled"], m.States["denied"])
	}
	var problems []string
	for _, m := range r.Mandates {
		for _, p := range m.Problems {
			problems = append(problems, fmt.Sprintf("- %s: %s", m.ID, p))
		}
	}
	if len(problems) > 0 {
		fmt.Fprintf(&w, "\n## Problems\n\n%s\n", strings.Join(problems, "\n"))
	}
	return w.String()
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
