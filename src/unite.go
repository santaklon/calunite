package main

import (
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const DEFAULT_TITLE string = "Calunite Calendar"

// a hanging source must not block the merge job forever
var httpClient = &http.Client{Timeout: 30 * time.Second}

// properties kept inside a VEVENT in free_busy mode (whitelist, everything else is dropped)
var freeBusyKeep = map[string]bool{
	"UID": true, "DTSTAMP": true, "DTSTART": true, "DTEND": true, "DURATION": true,
	"RRULE": true, "RDATE": true, "EXDATE": true, "RECURRENCE-ID": true,
	"SEQUENCE": true, "STATUS": true, "CREATED": true, "LAST-MODIFIED": true,
	"X-MICROSOFT-CDO-BUSYSTATUS": true, "X-MICROSOFT-CDO-ALLDAYEVENT": true,
}

func fetchFile(name string) (string, error) {
	slog.Debug(fmt.Sprintf("Fetching file %v", name))
	content, err := os.ReadFile(name)
	return string(content), err
}

func IsUrl(str string) bool {
	u, err := url.Parse(str)
	return err == nil && u.Scheme != "" && u.Host != ""
}

func fetchUrl(url string) (string, error) {
	// don't log full URL, it usually contains a secret token
	slog.Debug("Fetching URL")

	// rewrite url, the webcal protocol is just https in disguise
	if strings.HasPrefix(url, "webcal") {
		url = strings.Replace(url, "webcal", "https", 1)
	}

	resp, err := httpClient.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("Got status code %d for a source URL", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	return string(body), nil
}

func fetch(thing string) (string, error) {
	if IsUrl(thing) {
		return fetchUrl(thing)
	}

	content, err := fetchFile(thing)
	if err == nil {
		// file exists and was read successfully
		return content, nil
	}

	// neither
	return "", fmt.Errorf("Error reading \"%s\" - %s", thing, err.Error())
}

// unfold RFC 5545 content lines (continuation lines start with space or tab)
func unfold(calendar string) []string {
	withoutCR := strings.ReplaceAll(calendar, "\r", "")
	var lines []string
	for line := range strings.SplitSeq(withoutCR, "\n") {
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') && len(lines) > 0 {
			lines[len(lines)-1] += line[1:]
			continue
		}
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// fold a content line to max. 75 octets per line without splitting UTF-8 characters
func fold(line string) string {
	var sb strings.Builder
	limit := 75
	for len(line) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		sb.WriteString(line[:cut])
		sb.WriteString("\r\n ")
		line = line[cut:]
		limit = 74 // continuation lines carry a leading space
	}
	sb.WriteString(line)
	sb.WriteString("\r\n")
	return sb.String()
}

// property name of a content line: "SUMMARY;LANGUAGE=de:x" -> "SUMMARY"
func propName(line string) string {
	end := strings.IndexAny(line, ";:")
	if end < 0 {
		return strings.ToUpper(line)
	}
	return strings.ToUpper(line[:end])
}

// value of a content line (after the first colon outside of quoted parameters)
func propValue(line string) string {
	inQuote := false
	for i, r := range line {
		switch r {
		case '"':
			inQuote = !inQuote
		case ':':
			if !inQuote {
				return line[i+1:]
			}
		}
	}
	return ""
}

func (calEntry *CalEntry) formatSUMMARY(originalLine string) string {
	if calEntry.EventFormat == nil {
		return originalLine
	}
	// also handles parameters, e.g. "SUMMARY;LANGUAGE=de-CH:title"
	inQuote := false
	for i, r := range originalLine {
		switch r {
		case '"':
			inQuote = !inQuote
		case ':':
			if !inQuote {
				return originalLine[:i+1] + fmt.Sprintf(*calEntry.EventFormat, originalLine[i+1:])
			}
		}
	}
	return originalLine
}

func (calEntry *CalEntry) freeBusy() bool {
	return calEntry.FreeBusy != nil && *calEntry.FreeBusy
}

// title of an event in free_busy mode: configured or default label,
// preceded by the optional status_prefix (e.g. "N.G. Busy")
func (calEntry *CalEntry) statusTitle(label *string, fallback string) string {
	title := fallback
	if label != nil {
		title = *label
	}
	if calEntry.Prefix != nil && strings.TrimSpace(*calEntry.Prefix) != "" {
		title = strings.TrimSpace(*calEntry.Prefix) + " " + title
	}
	return escapeText(title)
}

// escape a TEXT value according to RFC 5545 section 3.3.11
func escapeText(s string) string {
	return strings.NewReplacer("\\", "\\\\", ";", "\\;", ",", "\\,", "\n", "\\n").Replace(s)
}

// reduce one event (unfolded lines incl. BEGIN/END) to free/busy information.
// returns nil if the event does not block time (free, transparent, cancelled).
// such an event is kept as transparent "Free" if it overrides an occurrence of a
// recurring event (RECURRENCE-ID), otherwise that occurrence would show as busy.
func (calEntry *CalEntry) anonymize(event []string) []string {
	var out []string
	depth := 0
	status := ""
	free := false
	override := false
	for _, line := range event {
		name := propName(line)
		if name == "BEGIN" {
			depth++
			if depth == 1 {
				out = append(out, line)
			}
			continue
		}
		if name == "END" {
			if depth == 1 {
				title := calEntry.statusTitle(calEntry.BusyText, "Busy")
				switch {
				case free:
					title = calEntry.statusTitle(calEntry.FreeText, "Free")
					out = append(out, "TRANSP:TRANSPARENT")
				case status == "TENTATIVE":
					title = calEntry.statusTitle(calEntry.TentText, "Tentative")
				case status == "OOF":
					title = calEntry.statusTitle(calEntry.OofText, "Out of office")
				}
				// insert title right before END:VEVENT
				out = append(out, "SUMMARY:"+title, "CLASS:PUBLIC", line)
			}
			depth--
			continue
		}
		if depth != 1 {
			// nested components (e.g. VALARM) are dropped completely
			continue
		}
		value := strings.ToUpper(strings.TrimSpace(propValue(line)))
		switch name {
		case "RECURRENCE-ID":
			override = true
		case "TRANSP":
			if value == "TRANSPARENT" {
				free = true
			}
			// TRANSP is set explicitly at the end for free events
			continue
		case "STATUS":
			if value == "CANCELLED" {
				free = true
			}
			if value == "TENTATIVE" {
				status = "TENTATIVE"
			}
		case "X-MICROSOFT-CDO-BUSYSTATUS":
			if value == "FREE" {
				free = true
			}
			if value == "TENTATIVE" || value == "OOF" {
				status = value
			}
		}
		if freeBusyKeep[name] {
			out = append(out, line)
		}
	}
	if free && !override {
		return nil
	}
	return out
}

// extracts VEVENTs (processed) and VTIMEZONE definitions of a calendar
func (calEntry *CalEntry) extract(calendar string) (events string, timezones map[string]string) {
	var sbEvents strings.Builder
	timezones = map[string]string{}

	var block []string
	blockType := ""
	depth := 0
	for _, line := range unfold(calendar) {
		name := propName(line)
		value := strings.ToUpper(strings.TrimSpace(propValue(line)))

		if depth == 0 {
			if name == "BEGIN" && (value == "VEVENT" || value == "VTIMEZONE") {
				blockType = value
				depth = 1
				block = []string{line}
			}
			continue
		}

		block = append(block, line)
		if name == "BEGIN" {
			depth++
		} else if name == "END" {
			depth--
		}
		if depth > 0 {
			continue
		}

		// block complete
		switch blockType {
		case "VTIMEZONE":
			tzid := ""
			for _, l := range block {
				if propName(l) == "TZID" {
					tzid = propValue(l)
					break
				}
			}
			var sb strings.Builder
			for _, l := range block {
				sb.WriteString(fold(l))
			}
			timezones[tzid] = sb.String()
		case "VEVENT":
			if calEntry.freeBusy() {
				block = calEntry.anonymize(block)
			} else {
				for i, l := range block {
					if propName(l) == "SUMMARY" {
						block[i] = calEntry.formatSUMMARY(l)
					}
				}
			}
			for _, l := range block {
				sbEvents.WriteString(fold(l))
			}
		}
		block = nil
	}

	return sbEvents.String(), timezones
}

func (entry *CalEntry) fetchAndMerge() (string, error) {
	var sbEvents strings.Builder
	timezones := map[string]string{}

	for _, thing := range entry.Urls {
		content, err := fetch(thing)
		if err != nil {
			return "", err
		}

		events, tzs := entry.extract(content)
		sbEvents.WriteString(events)
		for id, tz := range tzs {
			if _, there := timezones[id]; !there {
				timezones[id] = tz
			}
		}
	}

	var sbMerged strings.Builder

	// header
	sbMerged.WriteString("BEGIN:VCALENDAR\r\n")
	sbMerged.WriteString("VERSION:2.0\r\n")

	title := DEFAULT_TITLE
	if entry.Title != nil {
		title = *entry.Title
	}
	sbMerged.WriteString(fold("X-WR-CALNAME:" + title))
	sbMerged.WriteString("PRODID:-//")
	sbMerged.WriteString(ProdID)
	sbMerged.WriteString("//NONSGML v1.0//EN\r\n")
	// optional refresh hint for subscribing clients (RFC 7986 + Microsoft extension)
	if entry.Refresh != nil {
		sbMerged.WriteString("REFRESH-INTERVAL;VALUE=DURATION:" + *entry.Refresh + "\r\n")
		sbMerged.WriteString("X-PUBLISHED-TTL:" + *entry.Refresh + "\r\n")
	}

	for _, id := range slices.Sorted(maps.Keys(timezones)) {
		sbMerged.WriteString(timezones[id])
	}
	sbMerged.WriteString(sbEvents.String())

	// footer
	sbMerged.WriteString("END:VCALENDAR\r\n")
	return sbMerged.String(), nil
}

func unite(caldata CalData) func() {
	// closures are awesome!
	return func() {
		for _, datum := range caldata {
			slog.Debug(fmt.Sprintf("Creating calendar %s", datum.File))

			// get merged calendar
			merged, err := datum.Entry.fetchAndMerge()
			if err != nil {
				slog.Warn(fmt.Sprintf("Failed to merge calendar %s, skipping update", datum.File), ErrAttr(err))
				continue
			}

			// create directory if it doesn't exist
			err = os.MkdirAll(filepath.Dir(datum.File), os.ModePerm)
			if err != nil {
				slog.Warn(fmt.Sprintf("Could not create directories for %s", datum.File), ErrAttr(err))
				continue
			}
			// write atomically, so clients never get a half-written file
			// dot prefix: not served while DOT_PRIVATE is enabled (default)
			tmp := filepath.Join(filepath.Dir(datum.File), "."+filepath.Base(datum.File)+".tmp")
			err = os.WriteFile(tmp, []byte(merged), 0666)
			if err == nil {
				err = os.Rename(tmp, datum.File)
			}
			if err != nil {
				slog.Warn(fmt.Sprintf("Could not write %s", datum.File), ErrAttr(err))
				continue
			}

			slog.Debug(fmt.Sprintf("Created calendar %s", datum.File))
		}
	}
}
