package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"google.golang.org/protobuf/testing/protocmp"

	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

func TestQuote(t *testing.T) {
	assert.Equal(t, "«Открыть гермодверь»", Quote("Открыть гермодверь"))
}

func TestEffectLine(t *testing.T) {
	assert.Equal(t, "Гермодверь Убежища 76: Заперта → Открыта", EffectLine("Гермодверь Убежища 76", "Заперта", "Открыта"))
}

func TestExpiryLine(t *testing.T) {
	tests := map[string]struct {
		expiresAt time.Time
		want      string
	}{
		"UTC":           {expiresAt: time.Date(2026, 11, 30, 21, 42, 30, 0, time.UTC), want: "Подтверждение действует до 21:42"},
		"local zone":    {expiresAt: time.Date(2026, 11, 30, 18, 42, 0, 0, time.UTC).In(time.FixedZone("MSK", 3*3600)), want: "Подтверждение действует до 21:42"},
		"leading zeros": {expiresAt: time.Date(2026, 12, 1, 0, 5, 0, 0, time.UTC), want: "Подтверждение действует до 00:05"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, ExpiryLine(tt.expiresAt))
		})
	}
}

func TestNewDescription(t *testing.T) {
	expiresAt := time.Date(2026, 11, 30, 21, 42, 0, 0, time.FixedZone("MSK", 3*3600))
	got := NewDescription("Одобрить запрос "+Quote("Открыть гермодверь"),
		[]string{EffectLine("Гермодверь Убежища 76", "Заперта", "Открыта")}, expiresAt)

	want := &agentv1.ConfirmationDescription{
		Title: "Claude просит подтвердить",
		Effects: []string{
			"Одобрить запрос «Открыть гермодверь»",
			"Гермодверь Убежища 76: Заперта → Открыта",
		},
		ExpiresAt: "2026-11-30T18:42:00Z",
	}
	assert.Empty(t, cmp.Diff(want, got, protocmp.Transform()))
}

func TestConfirmationMessage(t *testing.T) {
	expiresAt := time.Date(2026, 11, 30, 21, 42, 0, 0, time.UTC)
	description := NewDescription("Одобрить запрос «Открыть гермодверь»",
		[]string{"Гермодверь Убежища 76: Заперта → Открыта"}, expiresAt)

	assert.Equal(t,
		"Claude просит подтвердить:\n"+
			"• Одобрить запрос «Открыть гермодверь»\n"+
			"• Гермодверь Убежища 76: Заперта → Открыта\n"+
			"Подтверждение действует до 21:42.",
		ConfirmationMessage(description.GetEffects(), expiresAt))
}

func TestTextEffectLine(t *testing.T) {
	tests := map[string]struct {
		before, after string
		want          string
	}{
		"short texts are shown whole": {
			before: "СЛУЖЕБНАЯ СЕТЬ: ИЗОЛИРОВАНА", after: "СЛУЖЕБНАЯ СЕТЬ: ОТКЛЮЧЕНА",
			want: "Блок: «СЛУЖЕБНАЯ СЕТЬ: ИЗОЛИРОВАНА» → «СЛУЖЕБНАЯ СЕТЬ: ОТКЛЮЧЕНА»",
		},
		"an empty side": {
			before: "", after: "Смена приняла пост.",
			want: "Блок: пусто → «Смена приняла пост.»",
		},
		"a long text starts at a word before the first difference": {
			before: "ROBCO TERMLINK // УБЕЖИЩЕ 76\nЦЕНТРАЛЬНЫЙ ПУЛЬТ СМОТРИТЕЛЯ\nДЕНЬ ВОЗРОЖДЕНИЯ // 06:42",
			after:  "ROBCO TERMLINK // УБЕЖИЩЕ 76\nЦЕНТРАЛЬНЫЙ ПУЛЬТ СМОТРИТЕЛЯ\nДЕНЬ ВОЗРОЖДЕНИЯ // 07:15",
			want:   "Блок: «…// 06:42» → «…// 07:15»",
		},
		"a long text is cut at the budget": {
			before: "ИСТОЧНИК: РС-04 / НАСОСНАЯ СТАНЦИЯ\nУЧЁТНАЯ ЗАПИСЬ: УДАЛЕНА\nМАРШРУТ: УБЕЖИЩЕ 76 → АТЛАС → РС-04",
			after:  "ИСТОЧНИК: РС-05 / НАСОСНАЯ СТАНЦИЯ\nУЧЁТНАЯ ЗАПИСЬ: УДАЛЕНА\nМАРШРУТ: УБЕЖИЩЕ 76 → АТЛАС → РС-04",
			want:   "Блок: «…РС-04 / НАСОСНАЯ СТАНЦИЯ⏎УЧЁТНАЯ ЗАПИСЬ:…» → «…РС-05 / НАСОСНАЯ СТАНЦИЯ⏎УЧЁТНАЯ ЗАПИСЬ:…»",
		},
		"a long word keeps the context before the difference": {
			before: strings.Repeat("а", 50) + "Б", after: strings.Repeat("а", 50) + "В",
			want: "Блок: «…ааааааааааааБ» → «…ааааааааааааВ»",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, textEffectLine("Блок", tt.before, tt.after))
		})
	}
}
