package main

import (
	"encoding/json"
	"testing"
)

func TestParseOllamaFixtures(t *testing.T) {
	const balance = `{"included":{"session":{"remaining_percent":61.6,"resets_at":"2026-12-08T20:00:00Z"},"weekly":{"remaining_percent":56.2,"resets_at":"2026-12-14T00:00:00Z"}},"purchased":{"balance_usd":0}}`
	var b apiBalance
	if err := json.Unmarshal([]byte(balance), &b); err != nil {
		t.Fatal(err)
	}
	if got := windowBucket("session", b.Included.Session).RemainingFraction; got != 0.616 {
		t.Fatalf("session fraction=%v", got)
	}
	if got := windowBucket("weekly", b.Included.Weekly).RemainingFraction; got != 0.562 {
		t.Fatalf("weekly fraction=%v", got)
	}
	const usage = `{"range":"30d","scope":"account","granularity":"day","from":"2026-11-08T00:00:00Z","until":"2026-12-08T00:00:00Z","series":[{"date":"2026-12-07","total":1.25}]}`
	u, err := parseUsage([]byte(usage))
	if err != nil {
		t.Fatal(err)
	}
	if u.Range != "30d" || u.Granularity != "day" || len(u.Series) != 1 {
		t.Fatalf("unexpected usage summary: %+v", u)
	}
}
