// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package recoverykey_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"testing"

	"github.com/j-stuff/kauri/internal/recoverykey"
)

// Golden vectors, computed outside this package with Python:
//
//	n = int.from_bytes(sha256(b"kauri-recovery-key-v1:" + data).digest(), "big") >> 236
//	check = "".join(ALPHABET[(n >> s) & 31] for s in (15, 10, 5, 0))
//
// If one of these fails, the format has changed and printed keys no longer
// work. Fix the package, not the vector.
const (
	sample    = "H7KM-2QXV-9RTW-ZP4N-S8JY-G3VK-M6WT-JJTJ"
	sequence  = "0123-4567-89AB-CDEF-GHJK-MNPQ-RSTV-DJ4S"
	alphabet  = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	numGroups = 8
)

func mustParse(t *testing.T, s string) recoverykey.Key {
	t.Helper()
	k, err := recoverykey.Parse(s)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return k
}

func TestParseGoldenVectors(t *testing.T) {
	for _, want := range []string{sample, sequence} {
		if got := mustParse(t, want).Reveal(); got != want {
			t.Errorf("Reveal() = %q, want %q", got, want)
		}
	}
}

func TestParseIsForgiving(t *testing.T) {
	for name, typed := range map[string]string{
		"lower case":         strings.ToLower(sequence),
		"no dashes":          strings.ReplaceAll(sequence, "-", ""),
		"spaces for dashes":  strings.ReplaceAll(sequence, "-", " "),
		"extra dashes":       "-" + strings.ReplaceAll(sequence, "-", "--") + "-",
		"dash in wrong spot": "01-234567" + sequence[9:],
		"surrounding space":  " \t" + sequence + "\r\n",
		"no-break space":     strings.ReplaceAll(sequence, "-", "\u00a0"),
		"en dashes":          strings.ReplaceAll(sequence, "-", "\u2013"),
		"O for 0, I for 1":   "OI" + sequence[2:],
		"o for 0, i for 1":   "oi" + sequence[2:],
		"L for 1":            "0L" + sequence[2:],
		"l for 1":            "0l" + sequence[2:],
	} {
		t.Run(name, func(t *testing.T) {
			if got := mustParse(t, typed).Reveal(); got != sequence {
				t.Errorf("Reveal() = %q, want %q", got, sequence)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		typed string
		want  error
		text  string // must appear in the message
	}{
		"empty":                  {"", recoverykey.ErrLength, "got 0"},
		"one short":              {sample[:len(sample)-1], recoverykey.ErrLength, "got 31"},
		"one long":               {sample + "7", recoverykey.ErrLength, "got 33"},
		"group missing":          {sample[5:], recoverykey.ErrLength, "got 28"},
		"letter U":               {"u" + sample[1:], recoverykey.ErrCharacter, "'U'"},
		"punctuation":            {sample[:3] + "!" + sample[4:], recoverykey.ErrCharacter, "'!'"},
		"non-ASCII":              {"é" + sample[1:], recoverykey.ErrCharacter, "'é'"},
		"dotless i":              {"0ı" + sequence[2:], recoverykey.ErrCharacter, "'ı'"},
		"character beats length": {"?", recoverykey.ErrCharacter, "'?'"},
		"typo":                   {"J" + sample[1:], recoverykey.ErrCheck, "typo"},
	} {
		t.Run(name, func(t *testing.T) {
			k, err := recoverykey.Parse(tc.typed)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Parse error = %v, want %v", err, tc.want)
			}
			if !strings.Contains(err.Error(), tc.text) {
				t.Errorf("error %q does not mention %q", err, tc.text)
			}
			assertNoLeak(t, err.Error())
			if got := k.Group(1); got != "" {
				t.Errorf("failed Parse returned a key with group 1 = %q", got)
			}
		})
	}
}

// Every way to mistype one character of the sample must be caught.
func TestParseRejectsEverySubstitution(t *testing.T) {
	tried := 0
	for i := range sample {
		if sample[i] == '-' {
			continue
		}
		for _, c := range alphabet {
			if byte(c) == sample[i] {
				continue
			}
			tried++
			if _, err := recoverykey.Parse(sample[:i] + string(c) + sample[i+1:]); !errors.Is(err, recoverykey.ErrCheck) {
				t.Errorf("position %d as %q: error = %v, want ErrCheck", i, c, err)
			}
		}
	}
	if want := 32 * 31; tried != want { // 28 data and 4 check characters
		t.Errorf("tried %d substitutions, want %d", tried, want)
	}
}

func TestParseRejectsAdjacentTranspositions(t *testing.T) {
	for _, key := range []string{sample, sequence} {
		data := strings.ReplaceAll(key, "-", "")
		for i := range len(data) - 1 {
			if data[i] == data[i+1] {
				continue // swapping equal characters changes nothing
			}
			swapped := data[:i] + data[i+1:i+2] + data[i:i+1] + data[i+2:]
			if _, err := recoverykey.Parse(swapped); !errors.Is(err, recoverykey.ErrCheck) {
				t.Errorf("swap at %d: error = %v, want ErrCheck", i, err)
			}
		}
	}
}

// assertNoLeak fails if out holds any group of sample, as text, as hex or as
// decimal bytes. Every group of sample has a letter outside A-F, so a printed
// address cannot match by accident.
func assertNoLeak(t *testing.T, out string) {
	t.Helper()
	for _, g := range strings.Split(sample, "-") {
		decimal := strings.Trim(fmt.Sprint([]byte(g)), "[]")
		for _, form := range []string{g, hex.EncodeToString([]byte(g)), decimal} {
			if strings.Contains(strings.ToUpper(out), strings.ToUpper(form)) {
				t.Errorf("output leaks key group %q: %s", g, out)
			}
		}
	}
}

func TestGenerate(t *testing.T) {
	shape := regexp.MustCompile(`^([0-9A-HJKMNP-TV-Z]{4}-){7}[0-9A-HJKMNP-TV-Z]{4}$`)
	seen := map[string]bool{}
	var used [28]map[byte]bool // characters seen at each data position
	for range 2000 {
		k, err := recoverykey.Generate()
		if err != nil {
			t.Fatal(err)
		}
		s := k.Reveal()
		if !shape.MatchString(s) {
			t.Fatalf("Reveal() = %q, not 8 dashed groups of Crockford base32", s)
		}
		if got := mustParse(t, s).Reveal(); got != s {
			t.Fatalf("Parse(%q).Reveal() = %q", s, got)
		}
		if seen[s] {
			t.Fatalf("key %q generated twice", s)
		}
		seen[s] = true
		for i, c := range []byte(strings.ReplaceAll(s, "-", "")[:28]) {
			if used[i] == nil {
				used[i] = map[byte]bool{}
			}
			used[i][c] = true
		}
	}
	// All 5 bits must vary at every position. The chance of a false alarm is
	// about 28 * 32 * (31/32)^2000, under 1 in 10^24.
	for i, chars := range used {
		if len(chars) != 32 {
			t.Errorf("position %d only ever used %d of 32 characters", i, len(chars))
		}
	}
}

const redacted = "[recovery key redacted]"

type exportedHolder struct{ Key recoverykey.Key }

type hiddenHolder struct{ key recoverykey.Key }

type embeddedHolder struct{ recoverykey.Key }

func TestFmtNeverLeaks(t *testing.T) {
	k := mustParse(t, sample)

	for _, verb := range []string{"%v", "%+v", "%s", "%q", "%#v"} {
		out := fmt.Sprintf(verb, k)
		assertNoLeak(t, out)
		if !strings.Contains(out, redacted) {
			t.Errorf("Sprintf(%q, key) = %s, want it to say %s", verb, out, redacted)
		}
	}
	for _, s := range []string{k.String(), k.GoString(), fmt.Sprint(k), fmt.Sprintln(&k)} {
		assertNoLeak(t, s)
	}

	// fmt does not call methods on unexported fields, so hiddenHolder shows
	// what fmt prints for the raw contents of a Key.
	values := map[string]any{
		"key": k, "pointer": &k,
		"exported": exportedHolder{k}, "pointer to exported": &exportedHolder{k},
		"hidden": hiddenHolder{k}, "pointer to hidden": &hiddenHolder{k},
		"embedded": embeddedHolder{k},
		"slice":    []recoverykey.Key{k}, "hidden in map": map[string]hiddenHolder{"k": {k}},
		"nested twice": struct{ h hiddenHolder }{hiddenHolder{k}},
	}
	for name, v := range values {
		for _, verb := range []string{"%v", "%+v", "%s", "%q", "%#v", "%x", "%X", "% x", "%d", "%c", "%U", "%t", "%p"} {
			t.Run(name+" "+verb, func(t *testing.T) {
				assertNoLeak(t, fmt.Sprintf(verb, v))
			})
		}
	}
}

func TestSlogNeverLeaks(t *testing.T) {
	k := mustParse(t, sample)
	var buf bytes.Buffer
	for name, h := range map[string]slog.Handler{
		"text": slog.NewTextHandler(&buf, nil),
		"json": slog.NewJSONHandler(&buf, nil),
	} {
		t.Run(name, func(t *testing.T) {
			buf.Reset()
			slog.New(h).Info("m", "key", k)
			if !strings.Contains(buf.String(), redacted) {
				t.Errorf("log line does not say %s: %s", redacted, buf.String())
			}
			slog.New(h).With("with", k).Info("m", "pointer", &k,
				"exported", exportedHolder{k}, "hidden", hiddenHolder{k}, "embedded", embeddedHolder{k})
			assertNoLeak(t, buf.String())
		})
	}
}

func TestJSONNeverLeaks(t *testing.T) {
	k := mustParse(t, sample)
	for _, v := range []any{k, &k, exportedHolder{k}, hiddenHolder{k}, embeddedHolder{k}} {
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("Marshal(%T): %v", v, err)
		}
		assertNoLeak(t, string(out))
	}
}

func TestGroup(t *testing.T) {
	k := mustParse(t, sample)
	for i, want := range strings.Split(sample, "-") {
		if got := k.Group(i + 1); got != want {
			t.Errorf("Group(%d) = %q, want %q", i+1, got, want)
		}
	}
	for _, i := range []int{math.MinInt, -1, 0, 9, math.MaxInt} {
		if got := k.Group(i); got != "" {
			t.Errorf("Group(%d) = %q, want empty", i, got)
		}
	}
}

func TestMatchesGroup(t *testing.T) {
	k := mustParse(t, sequence)
	for i, g := range strings.Split(sequence, "-") {
		if !k.MatchesGroup(i+1, g) {
			t.Errorf("MatchesGroup(%d, %q) = false", i+1, g)
		}
	}
	for _, tc := range []struct {
		i     int
		typed string
		want  bool
	}{
		{1, "oi23", true},
		{1, "0L23", true},
		{3, " 89-ab ", true},
		{1, "4567", false}, // another group
		{1, "0124", false},
		{1, "", false},
		{1, "012", false},
		{1, "01234", false},
		{1, "012!", false},
		{1, sequence, false},
		{0, "", false},
		{0, "0123", false},
		{9, "", false},
		{math.MinInt, "", false},
		{math.MaxInt, "", false},
	} {
		if got := k.MatchesGroup(tc.i, tc.typed); got != tc.want {
			t.Errorf("MatchesGroup(%d, %q) = %v, want %v", tc.i, tc.typed, got, tc.want)
		}
	}
}

func TestZeroKeyIsUnusable(t *testing.T) {
	var k recoverykey.Key
	func() {
		defer func() {
			if r := recover(); r != "recoverykey: Reveal called on a zero Key" {
				t.Errorf("Reveal on a zero Key: recovered %v, want a clear panic", r)
			}
		}()
		_ = k.Reveal()
	}()
	if got := k.Group(1); got != "" {
		t.Errorf("Group(1) = %q, want empty", got)
	}
	if k.MatchesGroup(1, "") || k.MatchesGroup(1, "0000") {
		t.Error("a zero Key matched a typed group")
	}
	if got := fmt.Sprintf("%v %#v", k, k); got != redacted+" "+redacted {
		t.Errorf("formatted zero Key = %q", got)
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{sample, sequence, strings.ToLower(sample), "", "oi", "é\xff", sample + "0"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, typed string) {
		k, err := recoverykey.Parse(typed)
		if err != nil {
			if !errors.Is(err, recoverykey.ErrLength) && !errors.Is(err, recoverykey.ErrCharacter) && !errors.Is(err, recoverykey.ErrCheck) {
				t.Fatalf("unknown error kind: %v", err)
			}
			return
		}
		again, err := recoverykey.Parse(k.Reveal())
		if err != nil || again.Reveal() != k.Reveal() {
			t.Fatalf("canonical form of %q does not round-trip: %v", typed, err)
		}
	})
}
