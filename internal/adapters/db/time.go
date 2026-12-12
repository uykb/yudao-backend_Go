package db

import (
	"fmt"
	"strings"
	"time"
)

var shanghaiLoc = initShanghaiLoc()

func initShanghaiLoc() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil || loc == nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

// ShanghaiLoc returns the Asia/Shanghai location (with CST+8 fallback).
func ShanghaiLoc() *time.Location {
	return shanghaiLoc
}

// NowShanghai returns current wall-clock time in Asia/Shanghai.
func NowShanghai() time.Time {
	return time.Now().In(shanghaiLoc)
}

// FormatDateTime formats time as "2006-01-02 15:04:05" in Asia/Shanghai.
func FormatDateTime(t time.Time) string {
	return t.In(shanghaiLoc).Format("2006-01-02 15:04:05")
}

// FormatDate formats time as "2006-01-02" in Asia/Shanghai.
func FormatDate(t time.Time) string {
	return t.In(shanghaiLoc).Format("2006-01-02")
}

// LocalTime scans SQLite TEXT / time.Time values anchored to Asia/Shanghai wall-clock time.
type LocalTime struct {
	Time time.Time
}

func (lt *LocalTime) Scan(src interface{}) error {
	if src == nil {
		lt.Time = time.Time{}
		return nil
	}
	parsed, ok, err := parseWallTime(src)
	if err != nil {
		return err
	}
	if !ok {
		lt.Time = time.Time{}
		return nil
	}
	lt.Time = parsed
	return nil
}

// NullLocalTime scans nullable SQLite TEXT / time.Time values anchored to Asia/Shanghai wall-clock time.
type NullLocalTime struct {
	Time  time.Time
	Valid bool
}

func (nlt *NullLocalTime) Scan(src interface{}) error {
	if src == nil {
		nlt.Time = time.Time{}
		nlt.Valid = false
		return nil
	}
	parsed, ok, err := parseWallTime(src)
	if err != nil {
		nlt.Time = time.Time{}
		nlt.Valid = false
		return err
	}
	nlt.Time = parsed
	nlt.Valid = ok
	return nil
}

func parseWallTime(src interface{}) (time.Time, bool, error) {
	switch v := src.(type) {
	case time.Time:
		if v.IsZero() {
			return time.Time{}, false, nil
		}
		return time.Date(v.Year(), v.Month(), v.Day(), v.Hour(), v.Minute(), v.Second(), v.Nanosecond(), shanghaiLoc), true, nil
	case []byte:
		return parseWallTimeString(string(v))
	case string:
		return parseWallTimeString(v)
	default:
		return time.Time{}, false, fmt.Errorf("unsupported time scan type %T", src)
	}
}

func parseWallTimeString(raw string) (time.Time, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, nil
	}

	// Handle fractional seconds with trailing Z or offset, preserving wall-clock if naive,
	// or converting RFC3339 timestamps into Asia/Shanghai.
	if strings.Contains(s, "T") && (strings.HasSuffix(s, "Z") || strings.Contains(s, "+")) {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			inSH := t.In(shanghaiLoc)
			return time.Date(inSH.Year(), inSH.Month(), inSH.Day(), inSH.Hour(), inSH.Minute(), inSH.Second(), inSH.Nanosecond(), shanghaiLoc), true, nil
		}
	}

	layouts := []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, s, shanghaiLoc); err == nil {
			return t, true, nil
		}
	}
	return time.Time{}, false, fmt.Errorf("cannot parse time string %q", s)
}
