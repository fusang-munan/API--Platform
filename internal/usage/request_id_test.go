package usage

import "testing"

func TestIsSafeRequestIDMatchesStudentReceiptPath(t *testing.T) {
	for _, value := range []string{"018f0714-9a1b-7cc0-8a48-aed2b511dd43", "req_123.ab:~", "a"} {
		if !IsSafeRequestID(value) {
			t.Errorf("expected safe request ID %q", value)
		}
	}
	for _, value := range []string{"", ".", "..", "a/b", "a\\b", "a\x00b", " leading", "trailing ", "a\nb", "中文", string(make([]byte, 129))} {
		if IsSafeRequestID(value) {
			t.Errorf("expected unsafe request ID %q to be rejected", value)
		}
	}
	if SingleSafeRequestID([]string{"same", "duplicate"}) != "" || SingleSafeRequestID([]string{"safe"}) != "safe" {
		t.Fatal("header parsing must accept exactly one safe value")
	}
}
