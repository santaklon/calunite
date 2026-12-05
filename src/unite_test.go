package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Outlook/Exchange style feed: Windows TZID with VTIMEZONE, SUMMARY with
// parameters, folded lines, nested VALARM
const testOutlookFeed = "BEGIN:VCALENDAR\r\n" +
	"BEGIN:VTIMEZONE\r\nTZID:W. Europe Standard Time\r\n" +
	"BEGIN:STANDARD\r\nDTSTART:16010101T030000\r\nTZOFFSETFROM:+0200\r\nTZOFFSETTO:+0100\r\nEND:STANDARD\r\n" +
	"END:VTIMEZONE\r\n" +
	"BEGIN:VEVENT\r\nUID:1\r\nSUMMARY;LANGUAGE=de-CH:Meeting\r\n" +
	"DTSTART;TZID=W. Europe Standard Time:20261207T090000\r\n" +
	"DTEND;TZID=W. Europe Standard Time:20261207T100000\r\n" +
	"LOCATION:Room 1\r\nDESCRIPTION:notes\r\n that continue\r\n" +
	"BEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:Reminder\r\nEND:VALARM\r\n" +
	"END:VEVENT\r\n" +
	"BEGIN:VEVENT\r\nUID:2\r\nSUMMARY:A very long title that is folded across two lines because of the 75 \r\n octet limit\r\n" +
	"DTSTART:20261208T090000Z\r\nEND:VEVENT\r\n" +
	"END:VCALENDAR\r\n"

// Google style feed: LF line endings, IANA TZID, repeated VTIMEZONE
const testGoogleFeed = "BEGIN:VCALENDAR\n" +
	"BEGIN:VTIMEZONE\nTZID:W. Europe Standard Time\nEND:VTIMEZONE\n" +
	"BEGIN:VEVENT\nUID:3\nSUMMARY:Appointment\nDTSTART;TZID=Europe/Zurich:20261210T140000\n" +
	"RRULE:FREQ=WEEKLY;COUNT=3\nEND:VEVENT\n" +
	"END:VCALENDAR\n"

func writeFeeds(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	for name, content := range map[string]string{"outlook.ics": testOutlookFeed, "google.ics": testGoogleFeed} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	return paths
}

func TestFoldUnfoldRoundtrip(t *testing.T) {
	line := "SUMMARY:" + strings.Repeat("ä", 100)
	folded := fold(line)
	for _, l := range strings.Split(strings.TrimSuffix(folded, "\r\n"), "\r\n") {
		if len(l) > 75 {
			t.Errorf("folded line longer than 75 octets: %q", l)
		}
	}
	if got := strings.Join(unfold(folded), ""); got != line {
		t.Errorf("roundtrip mismatch: %q", got)
	}
}

func TestEventFormatWithParametersAndFolding(t *testing.T) {
	format := "[Work] %s"
	entry := CalEntry{EventFormat: &format}
	events, _ := entry.extract(testOutlookFeed)

	if !strings.Contains(events, "SUMMARY;LANGUAGE=de-CH:[Work] Meeting") {
		t.Errorf("SUMMARY with parameters not formatted:\n%s", events)
	}
	if !strings.Contains(strings.Join(unfold(events), "\n"), "SUMMARY:[Work] A very long title that is folded across two lines because of the 75 octet limit") {
		t.Errorf("folded SUMMARY not formatted:\n%s", events)
	}
}

func TestMergeKeepsTimezonesAndEvents(t *testing.T) {
	entry := CalEntry{Urls: writeFeeds(t)}
	merged, err := entry.fetchAndMerge()
	if err != nil {
		t.Fatal(err)
	}

	if n := strings.Count(merged, "BEGIN:VTIMEZONE"); n != 1 {
		t.Errorf("expected 1 deduplicated VTIMEZONE, got %d", n)
	}
	if n := strings.Count(merged, "BEGIN:VEVENT"); n != 3 {
		t.Errorf("expected 3 events, got %d", n)
	}
	if !strings.Contains(merged, "BEGIN:VALARM") {
		t.Error("nested VALARM must be kept")
	}
	if strings.Index(merged, "BEGIN:VTIMEZONE") > strings.Index(merged, "BEGIN:VEVENT") {
		t.Error("VTIMEZONE must precede events")
	}
	for _, l := range strings.Split(merged, "\r\n") {
		if len(l) > 75 {
			t.Errorf("line longer than 75 octets: %q", l)
		}
	}
}
