package logscrub

import (
	"crypto/rand"
	"reflect"
	"strings"
	"testing"
)

func TestAdditionalPatternsPreserveConfiguredAndDefaultRedaction(t *testing.T) {
	t.Setenv("DURPDEPLOY_EXTRA_SCRUB_PATTERNS", `configured-proof`)
	scrubber := New([]string{"release-proof"}, `(?i:hostname-proof)`)
	got := scrubber.Scrub(
		"release-proof configured-proof HoStNaMe-PrOoF Bearer common-proof",
	)
	if got != "[REDACTED] [REDACTED] [REDACTED] [REDACTED]" {
		t.Fatal("an additional pattern disabled existing redaction")
	}
	if got := New(nil).Scrub("hostname-proof"); got != "hostname-proof" {
		t.Fatalf("per-check pattern changed global defaults: %q", got)
	}
}

func TestScrubPartsRedactsOneLiteralAcrossChunks(t *testing.T) {
	scrubber := New([]string{"top-secret"})
	got := scrubber.ScrubParts([]string{"prefix top", "-sec", "ret suffix"})
	want := []string{"prefix [REDACTED]", "", " suffix"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("split literal did not produce the expected redacted parts")
	}
}

func TestScrubPartsRedactsLiteralsAtEverySplit(t *testing.T) {
	canary := rand.Text()
	for _, literal := range []string{canary, canary[:12] + "\n" + canary[12:]} {
		scrubber := New([]string{literal[:8], literal})
		for split := 0; split <= len(literal); split++ {
			parts := []string{
				"before " + literal[:split], "", literal[split:] + " after",
			}
			got := strings.Join(scrubber.ScrubParts(parts), "")
			if got != "before [REDACTED] after" {
				t.Fatalf(
					"literal redaction failed at split %d of %d",
					split,
					len(literal),
				)
			}
		}
	}
}

func TestInvalidUTF8LiteralRedaction(t *testing.T) {
	// Given: a known credential can contain percent-decoded non-UTF-8 bytes.
	for _, secret := range []string{"private\xffproof", "private\xff\xfeproof"} {
		scrubber := New([]string{secret})
		// When: the log contains original bytes or their displayed rune form.
		for _, value := range []string{secret, string([]rune(secret))} {
			got := scrubber.ScrubParts([]string{"safe pri", value[3:], " done"})
			// Then: the whole credential is redacted across chunks.
			if !reflect.DeepEqual(
				got,
				[]string{"safe [REDACTED]", "", " done"},
			) {
				t.Fatal("invalid UTF-8 literal was not redacted")
			}
		}
		if got := scrubber.Scrub(
			"safe privateXproof done",
		); got != "safe privateXproof done" {
			t.Fatalf("ordinary output changed: %q", got)
		}
	}
}

func TestPendingBytesDoesNotHoldCredentialNameSuffixInWord(t *testing.T) {
	if got := New(nil).PendingBytes("monkey"); got != 0 {
		t.Fatalf("PendingBytes(monkey)=%d want=0", got)
	}
}

func TestPendingBytesHoldsCaseInsensitiveAssignmentPrefix(t *testing.T) {
	if got := New(nil).PendingBytes("prefix PASS"); got != 4 {
		t.Fatalf("PendingBytes(prefix PASS)=%d want=4", got)
	}
}

func TestPendingBytesHoldsConfiguredPatternPrefix(t *testing.T) {
	scrubber := NewWithPatterns(nil, []string{`CUSTOM-[0-9]+`})
	for _, text := range []string{"CUSTOM-", "CUSTOM-1", "CUSTOM-123"} {
		if got := scrubber.PendingBytes("prefix " + text); got != len(text) {
			t.Errorf("PendingBytes(%q)=%d want=%d", text, got, len(text))
		}
	}
	if got := scrubber.PendingBytes("CUSTOM-123 done"); got != 0 {
		t.Errorf("PendingBytes(terminated match)=%d want=0", got)
	}
}

func TestPendingBytesHoldsConfiguredPatternsWithoutSafePrefix(t *testing.T) {
	tests := []struct {
		pattern string
		text    string
		want    int
	}{
		{`CUSTOM-[0-9]{3}`, "CUSTOM-1", len("CUSTOM-1")},
		{`(foo|bar)[0-9]+`, "safe foo1", len("foo1")},
	}
	for _, test := range tests {
		scrubber := NewWithPatterns(nil, []string{test.pattern})
		if got := scrubber.PendingBytes(test.text); got != test.want {
			t.Errorf(
				"pattern %q: PendingBytes()=%d want=%d",
				test.pattern,
				got,
				test.want,
			)
		}
	}
}

func TestPendingBytesHoldsMultilineConfiguredPattern(t *testing.T) {
	scrubber := NewWithPatterns(nil, []string{"CUSTOM-\\n[0-9]+"})
	if got := scrubber.PendingBytes(
		"prefix CUSTOM-\n",
	); got != len("CUSTOM-\n") {
		t.Fatalf("PendingBytes()=%d want=%d", got, len("CUSTOM-\n"))
	}
}

func TestPendingBytesHoldsFromFirstRepeatedConfiguredPrefix(t *testing.T) {
	scrubber := NewWithPatterns(nil, []string{`CUSTOM-.*SECRET`})
	text := "CUSTOM-one\nCUSTOM-two"
	if got := scrubber.PendingBytes(text); got != len(text) {
		t.Fatalf("PendingBytes()=%d want=%d", got, len(text))
	}
}

func TestConfiguredPatternsIgnoreChunkSensitiveBoundaries(t *testing.T) {
	nonBoundary := NewWithPatterns(nil, []string{`foo\B`})
	if got := nonBoundary.Scrub("foo "); got != "[REDACTED] " {
		t.Errorf("Scrub(foo\\B)=%q", got)
	}

	wordBoundary := NewWithPatterns(nil, []string{`TOKEN\b`})
	if got := wordBoundary.Scrub("TOKENX"); got != "[REDACTED]X" {
		t.Errorf("Scrub(TOKEN\\b)=%q", got)
	}
}

func TestScrubIgnoresEmptyMatches(t *testing.T) {
	scrubber := NewConfigured([]string{"hidden"}, `^,$,\b,foo|,a*`, "")
	if got := scrubber.Scrub(""); got != "" {
		t.Fatalf("empty input became %q", got)
	}
	parts := []string{"ok fo", "o! aaa hidden Bearer proof"}
	want := []string{"ok [REDACTED]", "! [REDACTED] [REDACTED] [REDACTED]"}
	if got := scrubber.ScrubParts(parts); !reflect.DeepEqual(got, want) {
		t.Fatalf("ScrubParts() = %q, want %q", got, want)
	}
	got := scrubber.Scrub(strings.Join(parts, ""))
	if got != strings.Join(want, "") {
		t.Fatalf("Scrub() = %q", got)
	}
}

func TestPendingBytesHoldsNormalizedLeadingBoundaryPattern(t *testing.T) {
	scrubber := NewWithPatterns(nil, []string{`\b-[A-Z]+`})
	for _, text := range []string{"-", "-T", "-TOKEN"} {
		if got := scrubber.PendingBytes(text); got != len(text) {
			t.Errorf("PendingBytes(%q)=%d want=%d", text, got, len(text))
		}
	}
	if got := scrubber.PendingBytes("-TOKEN "); got != len("-TOKEN ") {
		t.Errorf("PendingBytes(overlap)=%d want=%d", got, len("-TOKEN "))
	}
	if got := scrubber.PendingBytes("-TOKEN d"); got != 0 {
		t.Errorf("PendingBytes(terminated)=%d want=0", got)
	}
}

func TestPendingBytesPreservesWholeStreamRedaction(t *testing.T) {
	tests := []struct {
		pattern string
		text    string
		want    string
	}{
		{
			`CUSTOM-[0-9]+`,
			"before CUSTOM-123\nafter",
			"before [REDACTED]\nafter",
		},
		{`CUSTOM-[0-9]{3}`, "CUSTOM-1234", "[REDACTED]4"},
		{`CUSTOM-(foo)?`, "CUSTOM-foo done", "[REDACTED] done"},
		{`foo|`, "ok foo done", "ok [REDACTED] done"},
		{`a*`, "ok aaa done", "ok [REDACTED] done"},
		{`(foo|bar)[0-9]+`, "safe bar42 done", "safe [REDACTED] done"},
		{
			`CUSTOM-.*SECRET`,
			"CUSTOM-one\nCUSTOM-two SECRET\nafter",
			"[REDACTED]\nafter",
		},
		{
			`(?m)^TOKEN=[^\n]+$`,
			"before\nTOKEN=secret\nafter",
			"before\n[REDACTED]\nafter",
		},
		{`\bTOKEN\b`, "before TOKEN after", "before [REDACTED] after"},
		{`foo\B`, "before foox after", "before [REDACTED]x after"},
		{`\BTOKEN[0-9]+`, "aTOKEN42 done", "a[REDACTED] done"},
		{`\b-[A-Z]+`, "a-TOKEN done", "a[REDACTED] done"},
		{`é+[0-9]+`, "before éé42 after", "before [REDACTED] after"},
	}
	for _, test := range tests {
		scrubber := NewWithPatterns(nil, []string{test.pattern})
		var emitted, pending string
		for _, next := range []byte(test.text) {
			pending += string([]byte{next})
			pendingBytes := scrubber.PendingBytes(pending)
			safeEnd := len(pending) - pendingBytes
			emitted += scrubber.Scrub(pending[:safeEnd])
			pending = pending[safeEnd:]
		}
		got := emitted + scrubber.Scrub(pending)
		whole := scrubber.Scrub(test.text)
		if got != test.want || whole != test.want {
			t.Errorf("pattern %q: streamed=%q whole=%q want=%q",
				test.pattern, got, whole, test.want)
		}
	}
}

func TestMalformedPatternDoesNotDisableValidRedaction(t *testing.T) {
	scrubber := NewWithPatterns(
		[]string{"release-secret"},
		[]string{`Bearer\s+[A-Za-z0-9]+`, `[`},
	)
	got := scrubber.Scrub("release-secret Bearer token")
	if got != "[REDACTED] [REDACTED]" {
		t.Fatalf("Scrub()=%q; malformed pattern disabled valid redaction", got)
	}
}

func TestAllInvalidPatternsAreInert(t *testing.T) {
	scrubber := NewWithPatterns(nil, []string{`[`, `(?P<`})
	if got := scrubber.Scrub("plain text"); got != "plain text" {
		t.Fatalf("Scrub()=%q want unchanged text", got)
	}
}
