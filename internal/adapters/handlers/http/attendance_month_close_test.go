package http

import (
	"testing"
	"time"
)

func TestValidateClosableMonth(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)

	// 1. Cannot close current month (2026-12 when now is 2026-12-12).
	nowMid := time.Date(2026, 12, 12, 14, 0, 0, 0, loc)
	if _, _, err := validateClosableMonth("2026-12", nowMid, loc); err == nil {
		t.Fatal("expected closing current month to be rejected")
	}

	// 2. Cannot close future month.
	if _, _, err := validateClosableMonth("2027-01", nowMid, loc); err == nil {
		t.Fatal("expected closing future month to be rejected")
	}

	// 3. Cannot close previous month before 10:30 on the 1st of current month.
	nowFirstEarly := time.Date(2026, 12, 1, 9, 15, 0, 0, loc)
	if _, _, err := validateClosableMonth("2026-11", nowFirstEarly, loc); err == nil {
		t.Fatal("expected closing previous month before 10:30 on 1st to be rejected")
	}

	// 4. Allowed on the 1st after 10:30.
	nowFirstLate := time.Date(2026, 12, 1, 10, 35, 0, 0, loc)
	start, end, err := validateClosableMonth("2026-11", nowFirstLate, loc)
	if err != nil {
		t.Fatalf("expected 2026-11 closable after 10:30 on Dec 1, got err=%v", err)
	}
	if start.Format("2006-01-02") != "2026-11-01" || end.Format("2006-01-02") != "2026-11-30" {
		t.Fatalf("unexpected range: %s .. %s", start.Format("2006-01-02"), end.Format("2006-01-02"))
	}

	// 5. Allowed on mid-month for previous month.
	start, end, err = validateClosableMonth("2026-11", nowMid, loc)
	if err != nil {
		t.Fatalf("expected 2026-11 closable on Dec 12, got err=%v", err)
	}
	if start.Format("2006-01-02") != "2026-11-01" || end.Format("2006-01-02") != "2026-11-30" {
		t.Fatalf("unexpected range: %s .. %s", start.Format("2006-01-02"), end.Format("2006-01-02"))
	}
}
