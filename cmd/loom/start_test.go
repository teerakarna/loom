package main

import (
	"testing"

	"github.com/teerakarna/loom/internal/ledger"
)

func TestGroupStartsMedianMinMax(t *testing.T) {
	starts := []ledger.SessionStart{{Lane: "a", Tokens: 30}, {Lane: "a", Tokens: 10}, {Lane: "b", Tokens: 7}, {Lane: "a", Tokens: 90}, {Lane: "b", Tokens: 8}}
	got := map[string]startGroup{}
	for _, g := range groupStarts(starts, func(s ledger.SessionStart) string { return s.Lane }) {
		got[g.label] = g
	}
	a, b := got["a"], got["b"]
	if a.median() != 30 || a.tokens[0] != 10 || a.tokens[len(a.tokens)-1] != 90 {
		t.Errorf("lane a = %v median %d, want median 30 over 10..90", a.tokens, a.median())
	}
	if b.median() != 7 {
		t.Errorf("lane b median = %d, want 7 (integer mean of 7 and 8)", b.median())
	}
}
