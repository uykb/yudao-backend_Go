package attendance

import "testing"

func TestFormatAndStripFactoryEmployeeNo(t *testing.T) {
	cases := []struct {
		raw      string
		factory  string
		wantFmt  string
		wantOrig string
	}{
		{"10035", "鳌头厂区", "a10035", "10035"},
		{"10035", "新和厂区", "x10035", "10035"},
		{"10035", "AOTOU", "a10035", "10035"},
		{"10035", "XINHE", "x10035", "10035"},
		{"a10035", "鳌头厂区", "a10035", "10035"},
		{"x10035", "新和厂区", "x10035", "10035"},
		{"A104", "新和厂区", "xA104", "A104"},
		{"C031", "鳌头厂区", "aC031", "C031"},
		{"A009", "鳌头厂区", "aA009", "A009"},
		{"", "新和厂区", "", ""},
	}

	for _, tc := range cases {
		got := FormatFactoryEmployeeNo(tc.raw, tc.factory)
		if got != tc.wantFmt {
			t.Errorf("FormatFactoryEmployeeNo(%q, %q) = %q, want %q", tc.raw, tc.factory, got, tc.wantFmt)
		}
		stripped := StripFactoryPrefix(got)
		if stripped != tc.wantOrig {
			t.Errorf("StripFactoryPrefix(%q) = %q, want %q", got, stripped, tc.wantOrig)
		}
	}
}
