package risk

import (
	"context"
	"testing"

	"github.com/shivemn/piegen/gateway/internal/domain"
)

func TestThresholdEdges(t *testing.T) {
	cases := []struct {
		score  int
		want   domain.Verdict
		reason domain.Reason
	}{
		{0, domain.VerdictAllow, ""},
		{39, domain.VerdictAllow, ""},
		{40, domain.VerdictRequireApproval, domain.ReasonRiskElevated},
		{75, domain.VerdictRequireApproval, domain.ReasonRiskElevated},
		{76, domain.VerdictDeny, domain.ReasonRiskHigh},
		{100, domain.VerdictDeny, domain.ReasonRiskHigh},
	}
	for _, c := range cases {
		if v, r := (Thresholds{}).Verdict(c.score); v != c.want || r != c.reason {
			t.Errorf("score %d: %s %q, want %s %q", c.score, v, r, c.want, c.reason)
		}
	}
	if v, _ := (Thresholds{Approve: 10, Deny: 20}).Verdict(15); v != domain.VerdictRequireApproval {
		t.Errorf("custom thresholds: %s", v)
	}
}

func TestNone(t *testing.T) {
	s, err := None{}.Score(context.Background(), Input{})
	if err != nil || s.Value != 0 || s.ModelVersion != "none" {
		t.Fatalf("%+v %v", s, err)
	}
}
