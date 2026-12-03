package agent

import (
	"slices"
	"strings"
	"time"

	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// confirmationTitle heads every confirmation, in Claude's dialog and on the
// Overseer card.
const confirmationTitle = "Claude просит подтвердить"

// The helpers below build the Russian confirmation text of
// contracts/agent-tools.md § Description format. A confirmed tool writes a
// headline such as "Одобрить запрос " + Quote(name), one EffectLine per
// effect with display names and states, and passes both in Confirmation; the
// engine adds the expiry.

// Quote returns name in Russian quotation marks, as headlines and effect lines
// name terminals, nodes, devices, commands, and characters.
func Quote(name string) string {
	return "«" + name + "»"
}

// EffectLine returns one «до → после» effect line, for example
// "Гермодверь Убежища 76: Заперта → Открыта".
func EffectLine(subject, before, after string) string {
	return subject + ": " + before + " → " + after
}

// ExpiryLine returns the trailing line of a confirmation, for example
// "Подтверждение действует до 21:42". It shows the time in expiresAt's own
// location, which is the GM's local time in production.
func ExpiryLine(expiresAt time.Time) string {
	return "Подтверждение действует до " + expiresAt.Format("15:04")
}

// NewDescription returns the description a confirmation carries: the title,
// the headline followed by the effect lines, and the expiry in RFC 3339 UTC.
func NewDescription(headline string, effects []string, expiresAt time.Time) *agentv1.ConfirmationDescription {
	lines := make([]string, 0, len(effects)+1)
	lines = append(lines, headline)
	lines = append(lines, effects...)
	return &agentv1.ConfirmationDescription{
		Title:     confirmationTitle,
		Effects:   lines,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
	}
}

// ConfirmationMessage returns the elicitation message of a confirmation: the
// title, one bullet per line of effects (the headline first), and the expiry.
func ConfirmationMessage(effects []string, expiresAt time.Time) string {
	var b strings.Builder
	b.WriteString(confirmationTitle + ":\n")
	for _, line := range effects {
		b.WriteString("• " + line + "\n")
	}
	b.WriteString(ExpiryLine(expiresAt) + ".")
	return b.String()
}

// Text excerpts keep a confirmation readable: each side of a text change
// shows at most excerptRunes runes, starting at most excerptContext runes
// before the first difference when a side is longer than that.
const (
	excerptRunes   = 40
	excerptContext = 12
)

// lineBreaks shows the line breaks of an authored text inside one effect
// line.
var lineBreaks = strings.NewReplacer("\r\n", "⏎", "\n", "⏎", "\r", "⏎", "\t", " ")

// textEffectLine returns the «до → после» effect line of a text change with a
// short excerpt of each side, for example
// "Терминал «Пульт»: текст приветствия: «…// 06:42» → «…// 07:15». Both
// excerpts start at the same word before the first difference, so the
// difference shows; an empty side reads «пусто».
func textEffectLine(subject, before, after string) string {
	b, a := []rune(lineBreaks.Replace(before)), []rune(lineBreaks.Replace(after))
	common := 0
	for common < len(b) && common < len(a) && b[common] == a[common] {
		common++
	}
	start := 0
	if max(len(b), len(a)) > excerptRunes && common > excerptContext {
		start = common - excerptContext
		// Begin at a word when one starts before the difference.
		if space := slices.IndexFunc(b[start:common], isWordBreak); space >= 0 {
			start += space + 1
		}
	}
	return EffectLine(subject, excerpt(b, start), excerpt(a, start))
}

// textExcerpt quotes the start of one text, as a new or removed text shows
// in an effect line.
func textExcerpt(text string) string {
	return excerpt([]rune(lineBreaks.Replace(text)), 0)
}

func isWordBreak(r rune) bool {
	return r == ' ' || r == '⏎'
}

// excerpt quotes at most excerptRunes runes of text from start, marking the
// cut ends with «…».
func excerpt(text []rune, start int) string {
	if len(text) == 0 {
		return "пусто"
	}
	end := min(len(text), start+excerptRunes)
	quoted := string(text[start:end])
	if start > 0 {
		quoted = "…" + quoted
	}
	if end < len(text) {
		quoted += "…"
	}
	return Quote(quoted)
}
