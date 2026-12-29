package jobs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

func mustParseSchedule(t *testing.T, expr string) *Schedule {
	t.Helper()
	s, err := ParseSchedule(expr)
	if err != nil {
		t.Fatalf("ParseSchedule(%q): %v", expr, err)
	}
	return s
}

func requireNext(t *testing.T, expr string, after time.Time, want time.Time) {
	t.Helper()
	s := mustParseSchedule(t, expr)
	got := s.Next(after)
	if !got.Equal(want) {
		t.Fatalf("%q next after %s = %s, want %s", expr, after.Format(time.RFC3339), got.Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

func TestParseScheduleCronNext(t *testing.T) {
	// Monday 2024-01-01 10:30:15 UTC.
	ref := time.Date(2024, 1, 1, 10, 30, 15, 0, time.UTC)

	cases := []struct {
		expr string
		want time.Time
	}{
		{"* * * * *", time.Date(2024, 1, 1, 10, 31, 0, 0, time.UTC)},
		{"*/15 * * * *", time.Date(2024, 1, 1, 10, 45, 0, 0, time.UTC)},
		{"0 12 * * *", time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)},
		{"0 12 * * 1-5", time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)},
		{"0 0 1 1 *", time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"0 0 * * 0", time.Date(2024, 1, 7, 0, 0, 0, 0, time.UTC)},
		{"0 0 * * 7", time.Date(2024, 1, 7, 0, 0, 0, 0, time.UTC)},
		{"0 9 * * 1,3,5", time.Date(2024, 1, 3, 9, 0, 0, 0, time.UTC)},
		// Both day fields restricted: either may match (Monday OR the 1st).
		{"0 0 1 * 1", time.Date(2024, 1, 8, 0, 0, 0, 0, time.UTC)},
		{"30 4 1,15 * *", time.Date(2024, 1, 15, 4, 30, 0, 0, time.UTC)},
		{"0 0 29 2 *", time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)},
		{"5-10/2 * * * *", time.Date(2024, 1, 1, 11, 5, 0, 0, time.UTC)},
		// Unrestricted day-of-week does not combine with an explicit list.
		{" 0 6 * * * ", time.Date(2024, 1, 2, 6, 0, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		requireNext(t, tc.expr, ref, tc.want)
	}

	// Next is strictly after the reference, even when the reference is an
	// exact matching minute boundary.
	exact := time.Date(2024, 1, 1, 10, 31, 0, 0, time.UTC)
	requireNext(t, "* * * * *", exact, time.Date(2024, 1, 1, 10, 32, 0, 0, time.UTC))

	// Weekend restriction.
	sat := time.Date(2024, 1, 6, 10, 0, 0, 0, time.UTC)
	requireNext(t, "0 12 * * 1-5", sat, time.Date(2024, 1, 8, 12, 0, 0, 0, time.UTC))
}

func TestParseScheduleMacrosAndEvery(t *testing.T) {
	ref := time.Date(2024, 1, 1, 10, 30, 15, 0, time.UTC)
	cases := []struct {
		expr string
		want time.Time
	}{
		{"@hourly", time.Date(2024, 1, 1, 11, 0, 0, 0, time.UTC)},
		{"@daily", time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)},
		{"@weekly", time.Date(2024, 1, 7, 0, 0, 0, 0, time.UTC)},
		{"@monthly", time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)},
		{"@yearly", time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"@annually", time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"@every 30s", ref.Add(30 * time.Second)},
		{"@every 1m30s", ref.Add(90 * time.Second)},
		{"@every 2h", ref.Add(2 * time.Hour)},
	}
	for _, tc := range cases {
		requireNext(t, tc.expr, ref, tc.want)
	}
}

func TestParseScheduleInvalid(t *testing.T) {
	invalid := []string{
		"", "   ", "not a cron", "1 2 3 4", "1 2 3 4 5 6",
		"@reboot", "@every", "@every 0s", "@every -5s", "@every nope",
		"@every 5", "@every 1d", "@every 30s extra", "@every 30s 40s",
		"@daily extra", "@hourly now", "@DAILY extra",
		"60 * * * *", "* 24 * * *", "* * 0 * *", "* * 32 * *",
		"* * * 0 *", "* * * 13 *", "* * * * 8",
		"*/0 * * * *", "*/x * * * *", "5-1 * * * *",
		"1,,2 * * * *", "1-2-3 * * * *", "*/ * * * *",
		"0 0 31 2 *", "0 0 30 2 *", "-,* * * * *", "1/* * * * *",
	}
	s, err := ParseSchedule("not a cron")
	if s != nil || err == nil {
		t.Fatalf("ParseSchedule invalid = %v, %v", s, err)
	}
	requireCode(t, err, errs.InvalidArgument)
	for _, expr := range invalid {
		s, err := ParseSchedule(expr)
		if err == nil {
			t.Fatalf("ParseSchedule(%q) succeeded unexpectedly", expr)
		}
		if s != nil {
			t.Fatalf("ParseSchedule(%q) returned non-nil schedule with error", expr)
		}
		requireCode(t, err, errs.InvalidArgument)
	}
}

func TestScheduleJSONBackwardCompatible(t *testing.T) {
	now := time.Date(2024, 1, 1, 10, 30, 0, 0, time.UTC)

	// An immediate job (no schedule) must not emit the new fields in the
	// common case, keeping the persisted JSON shape backward compatible.
	immediate := Job{
		ID: "job-1", PluginID: "p", Handler: "h", State: StateQueued,
		CreatedAt: now, UpdatedAt: now, LogRef: "job-1",
	}
	raw, err := json.Marshal(immediate)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	if _, ok := generic["schedule"]; ok {
		t.Fatalf("immediate job JSON unexpectedly has schedule: %s", raw)
	}
	if _, ok := generic["next_run_at"]; ok {
		t.Fatalf("immediate job JSON unexpectedly has next_run_at: %s", raw)
	}

	// Old persisted JSON without the new fields decodes fine.
	var old Job
	if err := json.Unmarshal([]byte(`{"id":"job-old","handler":"h","state":"QUEUED"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Schedule != "" || !old.NextRunAt.IsZero() {
		t.Fatalf("old job decoded with new fields set: %+v", old)
	}

	// Scheduled jobs round-trip schedule and next run time.
	scheduled := Job{
		ID: "job-2", PluginID: "p", Handler: "h", State: StateQueued,
		CreatedAt: now, UpdatedAt: now, LogRef: "job-2",
		Schedule: "@every 30s", NextRunAt: now.Add(30 * time.Second),
	}
	raw, err = json.Marshal(scheduled)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Job
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Schedule != scheduled.Schedule || !decoded.NextRunAt.Equal(scheduled.NextRunAt) {
		t.Fatalf("scheduled round trip = %+v, want %+v", decoded, scheduled)
	}
}
