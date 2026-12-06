package api

import (
	"testing"
	"time"
)

// The browser's clock arrives as milliseconds in a string (ubus checks numbers
// as 32-bit). Anything else is "no time sent", never a time near 1970.
func TestConnectRequestClientTime(t *testing.T) {
	want := time.Date(2026, 12, 7, 0, 13, 3, 0, time.UTC)
	ms := want.UnixMilli()
	for _, tc := range []struct {
		in   string
		want time.Time
	}{
		{itoa64(ms), want},
		{"", time.Time{}},
		{"0", time.Time{}},
		{"-5", time.Time{}},
		{"soon", time.Time{}},
	} {
		got := connectRequest{ClientTime: tc.in}.clientTime()
		if !got.Equal(tc.want) {
			t.Errorf("client_time %q: got %s, want %s", tc.in, got, tc.want)
		}
	}
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
