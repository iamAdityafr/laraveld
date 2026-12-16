package app

import "testing"

func TestParseLogEntries(t *testing.T) {
	t.Parallel()

	raw := "[2024-01-02 15:04:05] local.INFO: started\n" +
		"[2024-01-02 15:04:06] local.ERROR: boom\n" +
		"#0 /app/foo.php(10): bar()\n" +
		"#1 {main}\n" +
		"[2024-01-02 15:04:07] local.WARNING: careful\n"

	entries := parseLogEntries(raw)
	if len(entries) != 3 {
		t.Fatalf("got %d entries, want 3", len(entries))
	}

	if entries[1].Level != "ERROR" {
		t.Errorf("entry 1 level = %q, want ERROR", entries[1].Level)
	}

	if entries[1].Channel != "local" {
		t.Errorf("entry 1 channel = %q, want local", entries[1].Channel)
	}

	if got := entries[1].Message; got == "boom" || len(got) <= len("boom") {
		t.Errorf("entry 1 message should include stack trace, got %q", got)
	}
}
