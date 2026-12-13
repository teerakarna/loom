package main

import (
	"fmt"
	"testing"
	"time"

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

func TestWeekStartsKeepsUndatedOutOfTheWeekCap(t *testing.T) {
	starts := []ledger.SessionStart{{Tokens: 5}}
	monday := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	add := func(i int) {
		day := monday.AddDate(0, 0, 7*i).Format(time.DateOnly)
		starts = append(starts, ledger.SessionStart{Day: day, Tokens: 10})
	}
	for i := 0; i < startWeeksShown; i++ {
		add(i)
	}
	weeks, undated, earlier := weekStarts(starts)
	if len(weeks) != startWeeksShown || earlier != 0 || undated == nil || undated.tokens[0] != 5 {
		t.Errorf("weeks %d earlier %d undated %v, want all weeks, none hidden, undated apart", len(weeks), earlier, undated)
	}
	// The opposite: one week over the cap hides the oldest, and only a week.
	add(startWeeksShown)
	weeks, _, earlier = weekStarts(starts)
	if want := fmt.Sprintf("2026-W%02d", 3); len(weeks) != startWeeksShown || earlier != 1 || weeks[0].label != want {
		t.Errorf("weeks %d earlier %d first %s, want the oldest hidden and %s first", len(weeks), earlier, weeks[0].label, want)
	}
}
