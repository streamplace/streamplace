// Package transcript converts between timed words and the text and timings of
// a TAML 0.21 chunk (ing.dasl.taml.chunk; see docs/taml.md).
//
// Text is Unicode NFC. Tokens are separated by exactly one U+0020, unless the
// chunk carries tokenLengths, which give each token's length in bytes, with
// any whitespace belonging to the token it follows. `timings` pairs the Nth
// positive entry with the Nth token; a negative entry is a silence.
package transcript

import (
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Compact is the stored form of one transcript chunk. TokenLengths is nil
// under the space rule.
type Compact struct {
	Text         string
	StartMs      int64
	Timings      []int64
	TokenLengths []int64
}

// Word is one token with its span in milliseconds from the chunk's time base
// (the transcript's originMs).
type Word struct {
	Text    string
	StartMs int64
	EndMs   int64
}

// isSeparator reports whether a writer collapses r into a single U+0020:
// tabs, line breaks, and spaces. Non-breaking spaces stay inside tokens.
func isSeparator(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// Tokens splits writer input into tokens: NFC, then on runs of collapsible
// whitespace, discarding empty tokens.
func Tokens(text string) []string {
	return strings.FieldsFunc(norm.NFC.String(text), isSeparator)
}

// Encode packs words, which must be in time order, into the space-rule form.
// A word whose text holds whitespace is several tokens, so it is split and its
// span divided evenly between the pieces; a word with no text is dropped.
func Encode(words []Word) Compact {
	return encodeTokens(tokenize(words))
}

// EncodeAuthored is Encode for words that keep the whitespace after them (see
// WordsFromCues).
func EncodeAuthored(words []Word) Compact { return encodeTokens(words) }

// encodeTokens writes tokens back to back. Tokens that end in whitespace (see
// WordsFromCues) keep it, and the chunk then needs tokenLengths unless every
// separator is a single space.
func encodeTokens(tokens []Word) Compact {
	if len(tokens) == 0 {
		return Compact{Timings: []int64{}}
	}
	var text strings.Builder
	lengths := make([]int64, len(tokens))
	for i, t := range tokens {
		// A token keeps the whitespace after it, even the chunk's last one
		// (an authored line break); between tokens there is at least a space.
		tok := t.Text
		if i+1 < len(tokens) && tok == strings.TrimRightFunc(tok, isSeparator) {
			tok += " "
		}
		text.WriteString(tok)
		lengths[i] = int64(len(tok))
	}
	c := Compact{Text: text.String(), StartMs: tokens[0].StartMs, Timings: timings(tokens)}
	if !spaceRule(c.Text, len(tokens)) {
		c.TokenLengths = lengths
	}
	return c
}

// spaceRule reports whether text is n tokens separated by single spaces, with
// no other collapsible whitespace.
func spaceRule(text string, n int) bool {
	parts := strings.Split(text, " ")
	if len(parts) != n {
		return false
	}
	for _, p := range parts {
		if p == "" || strings.IndexFunc(p, isSeparator) >= 0 {
			return false
		}
	}
	return true
}

// timings writes each token's duration, at least 1 ms, with a silence before
// a token that starts after the previous one ended. An overlapping token just
// follows the previous one.
func timings(tokens []Word) []int64 {
	out := make([]int64, 0, len(tokens))
	cursor := tokens[0].StartMs
	for _, t := range tokens {
		if gap := t.StartMs - cursor; gap > 0 {
			out = append(out, -gap)
		}
		out = append(out, max(t.EndMs-t.StartMs, 1))
		cursor = t.EndMs
	}
	return out
}

// tokenize makes every Word hold exactly one NFC token with no whitespace.
func tokenize(words []Word) []Word {
	out := make([]Word, 0, len(words))
	for _, w := range words {
		toks := Tokens(w.Text)
		switch len(toks) {
		case 0:
		case 1:
			out = append(out, Word{Text: toks[0], StartMs: w.StartMs, EndMs: w.EndMs})
		default:
			out = append(out, spread(toks, w.StartMs, w.EndMs)...)
		}
	}
	return out
}

// spread lays tokens evenly, back to back, across [startMs, endMs). Boundaries
// are computed from the whole span, not accumulated, so rounding never drifts
// and the last token ends exactly at endMs.
func spread(tokens []string, startMs, endMs int64) []Word {
	n := int64(len(tokens))
	span := max(endMs-startMs, 0)
	out := make([]Word, len(tokens))
	for i, t := range tokens {
		out[i] = Word{
			Text:    t,
			StartMs: startMs + span*int64(i)/n,
			EndMs:   startMs + span*(int64(i)+1)/n,
		}
	}
	return out
}

// Decode unpacks a chunk into words with their spans, recovering from broken
// chunks as TAML readers do: extra timings are ignored, consecutive silences
// add up, a zero counts as a token with no duration, and tokens left without a
// timing are kept, without duration, where the timed ones end. Words decoded
// from tokenLengths keep their trailing whitespace.
func Decode(c Compact) []Word {
	var tokens []string
	if c.TokenLengths != nil {
		tokens = tokensFromLengths(c.Text, c.TokenLengths)
	} else {
		for _, t := range strings.Split(c.Text, " ") {
			if t != "" {
				tokens = append(tokens, t)
			}
		}
	}
	out := make([]Word, 0, len(tokens))
	cursor := c.StartMs
	for _, v := range c.Timings {
		if v < 0 {
			cursor += -v
			continue
		}
		if len(out) >= len(tokens) {
			break
		}
		out = append(out, Word{Text: tokens[len(out)], StartMs: cursor, EndMs: cursor + v})
		cursor += v
	}
	for _, t := range tokens[len(out):] {
		out = append(out, Word{Text: t, StartMs: cursor, EndMs: cursor})
	}
	return out
}

// tokensFromLengths cuts text by byte lengths: lengths running past the end
// are ignored, a token ending inside a character extends to its end, and text
// the lengths don't cover is one more token.
func tokensFromLengths(text string, lengths []int64) []string {
	var out []string
	pos := 0
	for _, n := range lengths {
		if n <= 0 || pos >= len(text) {
			continue
		}
		end := pos + int(n)
		if end > len(text) {
			break
		}
		for end < len(text) && !utf8.RuneStart(text[end]) {
			end++
		}
		out = append(out, text[pos:end])
		pos = end
	}
	if pos < len(text) {
		out = append(out, text[pos:])
	}
	return out
}
