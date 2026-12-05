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

func TestFreeBusyRemovesDetails(t *testing.T) {
	freeBusy := true
	entry := CalEntry{FreeBusy: &freeBusy, Urls: writeFeeds(t)}
	merged, err := entry.fetchAndMerge()
	if err != nil {
		t.Fatal(err)
	}

	for _, leak := range []string{"Meeting", "Room 1", "notes", "continue", "Reminder", "VALARM", "long title", "Appointment"} {
		if strings.Contains(merged, leak) {
			t.Errorf("free_busy output contains %q", leak)
		}
	}
	if n := strings.Count(merged, "SUMMARY:Busy"); n != 3 {
		t.Errorf("expected 3 busy events, got %d", n)
	}
	for _, keep := range []string{"DTSTART;TZID=W. Europe Standard Time:20261207T090000", "RRULE:FREQ=WEEKLY;COUNT=3", "BEGIN:VTIMEZONE"} {
		if !strings.Contains(merged, keep) {
			t.Errorf("free_busy output lost %q", keep)
		}
	}
}

func TestFreeBusyStatus(t *testing.T) {
	feed := "BEGIN:VCALENDAR\r\n" +
		"BEGIN:VEVENT\r\nUID:a\r\nSUMMARY:x\r\nDTSTART:20261201T090000Z\r\nTRANSP:TRANSPARENT\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:b\r\nSUMMARY:x\r\nDTSTART:20261201T090000Z\r\nSTATUS:CANCELLED\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:c\r\nSUMMARY:x\r\nDTSTART:20261201T090000Z\r\nX-MICROSOFT-CDO-BUSYSTATUS:FREE\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:d\r\nSUMMARY:x\r\nDTSTART:20261201T090000Z\r\nSTATUS:TENTATIVE\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:e\r\nSUMMARY:x\r\nDTSTART:20261201T090000Z\r\nX-MICROSOFT-CDO-BUSYSTATUS:OOF\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
	freeBusy := true
	entry := CalEntry{FreeBusy: &freeBusy}
	events, _ := entry.extract(feed)

	if n := strings.Count(events, "BEGIN:VEVENT"); n != 2 {
		t.Errorf("free, transparent and cancelled events must be skipped, got %d events", n)
	}
	if !strings.Contains(events, "SUMMARY:Tentative") || !strings.Contains(events, "SUMMARY:Out of office") {
		t.Errorf("status labels missing:\n%s", events)
	}
}

func TestRefreshInterval(t *testing.T) {
	refresh := "PT15M"
	entry := CalEntry{Refresh: &refresh}
	merged, err := entry.fetchAndMerge()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(merged, "REFRESH-INTERVAL;VALUE=DURATION:PT15M\r\n") || !strings.Contains(merged, "X-PUBLISHED-TTL:PT15M\r\n") {
		t.Errorf("refresh hint missing:\n%s", merged)
	}
}

func TestFreeBusyKeepsFreeRecurrenceOverrides(t *testing.T) {
	feed := "BEGIN:VCALENDAR\r\n" +
		"BEGIN:VEVENT\r\nUID:r\r\nSUMMARY:Weekly\r\nDTSTART:20261201T090000Z\r\nRRULE:FREQ=WEEKLY\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:r\r\nRECURRENCE-ID:20261208T090000Z\r\nSUMMARY:Weekly\r\nDTSTART:20261208T090000Z\r\nSTATUS:CANCELLED\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
	freeBusy := true
	entry := CalEntry{FreeBusy: &freeBusy}
	events, _ := entry.extract(feed)

	if n := strings.Count(events, "BEGIN:VEVENT"); n != 2 {
		t.Fatalf("cancelled occurrence of a recurring event must be kept, got %d events", n)
	}
	if !strings.Contains(events, "RECURRENCE-ID:20261208T090000Z\r\nDTSTART:20261208T090000Z\r\nSTATUS:CANCELLED\r\nTRANSP:TRANSPARENT\r\nSUMMARY:Free\r\n") {
		t.Errorf("cancelled occurrence must be transparent:\n%s", events)
	}
}

func TestFreeBusyStatusPrefixAndLabels(t *testing.T) {
	feed := "BEGIN:VCALENDAR\r\n" +
		"BEGIN:VEVENT\r\nUID:a\r\nSUMMARY:x\r\nDTSTART:20261201T090000Z\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:b\r\nSUMMARY:x\r\nDTSTART:20261201T090000Z\r\nSTATUS:TENTATIVE\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:c\r\nSUMMARY:x\r\nDTSTART:20261201T090000Z\r\nX-MICROSOFT-CDO-BUSYSTATUS:OOF\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:d\r\nRECURRENCE-ID:20261201T090000Z\r\nSUMMARY:x\r\nDTSTART:20261201T090000Z\r\nSTATUS:CANCELLED\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
	freeBusy := true
	prefix := " N.G. "
	oof := "Abwesend, Ferien"
	entry := CalEntry{FreeBusy: &freeBusy, Prefix: &prefix, OofText: &oof}
	events, _ := entry.extract(feed)

	for _, want := range []string{"SUMMARY:N.G. Busy\r\n", "SUMMARY:N.G. Tentative\r\n", "SUMMARY:N.G. Abwesend\\, Ferien\r\n", "SUMMARY:N.G. Free\r\n"} {
		if !strings.Contains(events, want) {
			t.Errorf("missing %q in:\n%s", want, events)
		}
	}
}
