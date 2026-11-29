package domain

import "testing"

func TestParseCreditsUsesMilliUnits(t *testing.T) {
	for _, test := range []struct {
		input string
		want  int64
	}{
		{"0", 0}, {"0.7", 700}, {"2000.000", 2_000_000}, {"1.005", 1005},
	} {
		got, err := ParseCredits(test.input)
		if err != nil || got != test.want {
			t.Fatalf("ParseCredits(%q) = %d, %v; want %d", test.input, got, err, test.want)
		}
	}
}

func TestParseCreditsRejectsUnsafeForms(t *testing.T) {
	for _, input := range []string{"-1", "+1", "1e3", "1.0000", "1000000001.000"} {
		if _, err := ParseCredits(input); err == nil {
			t.Fatalf("ParseCredits(%q) unexpectedly succeeded", input)
		}
	}
}

func TestParseMultiplierUsesTwoFractionDigits(t *testing.T) {
	for _, test := range []struct {
		input string
		want  int64
	}{
		{"0", 0}, {"0.00", 0}, {"1.25", 1250}, {"10.5", 10_500},
	} {
		got, err := ParseMultiplier(test.input)
		if err != nil || got != test.want {
			t.Fatalf("ParseMultiplier(%q) = %d, %v; want %d", test.input, got, err, test.want)
		}
	}
	if _, err := ParseMultiplier("1.255"); err == nil {
		t.Fatal("expected three fractional digits to be rejected")
	}
}

func TestFormatMultiplier(t *testing.T) {
	if FormatMultiplier(0) != "0.00" || FormatMultiplier(1250) != "1.25" || FormatMultiplier(1) != "0.001" {
		t.Fatalf("unexpected multiplier formatting")
	}
}

func TestValidateConfiguredMultiplierRejectsStoredUnsafeValues(t *testing.T) {
	for _, test := range []struct {
		milli int64
		want  string
	}{
		{0, "倍率 0.00 低于 0.01，请先修正"},
		{1, "倍率 0.001 低于 0.01，请先修正"},
		{1251, "倍率 1.251 超过两位小数，请先修正"},
	} {
		err := ValidateConfiguredMultiplier(test.milli)
		if domainErr, ok := err.(*Error); !ok || domainErr.Code != CodeValidation || domainErr.Message != test.want {
			t.Fatalf("ValidateConfiguredMultiplier(%d) = %v, want %q", test.milli, err, test.want)
		}
	}
	for _, milli := range []int64{10, 1250, MaxCreditMilli} {
		if err := ValidateConfiguredMultiplier(milli); err != nil {
			t.Fatalf("ValidateConfiguredMultiplier(%d): %v", milli, err)
		}
	}
}
