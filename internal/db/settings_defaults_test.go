package db

import "testing"

func TestDefaultSettings_RTKMaxChars(t *testing.T) {
	if got := DefaultSettings().RTKMaxChars; got != 200*1024 {
		t.Fatalf("DefaultSettings().RTKMaxChars = %d, want %d", got, 200*1024)
	}
}
