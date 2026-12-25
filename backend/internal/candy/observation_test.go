package candy

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCandyFrozenQuestion(t *testing.T) {
	require.Equal(t, "candy-v2", ProbeVersion)
	require.Equal(t, "df1a06950b3883d44cb2f1046164281bd7e6ba09c6792c3042e6658dfbb30eb5", fmt.Sprintf("%x", sha256.Sum256([]byte(ProbePrompt))))
	require.Equal(t, "candy-v1", Version)
	require.Equal(t, "cfa1acbd8dcd9ddf9fd99de0ce376cee47dcbfe6d8ae749f7ccd55f265f77a53", fmt.Sprintf("%x", sha256.Sum256([]byte(Prompt))))
	// Enumerate both shapes independently. A failure lacks both cross-flavour pairs.
	var fail [25][18]bool
	for apple := 0; apple <= 7; apple++ {
		for peach := 0; peach <= 9; peach++ {
			for melon := 0; melon <= 8; melon++ {
				for starApple := 0; starApple <= 7; starApple++ {
					for starPeach := 0; starPeach <= 6; starPeach++ {
						if apple*starPeach+peach*starApple > 0 {
							continue
						}
						for starMelon := 0; starMelon <= 4; starMelon++ {
							fail[apple+peach+melon][starApple+starPeach+starMelon] = true
						}
					}
				}
			}
		}
	}
	var winning [][2]int
	for round, row := range fail {
		for stars, canFail := range row {
			if !canFail && round+stars <= 21 {
				winning = append(winning, [2]int{round, stars})
			}
		}
	}
	require.Equal(t, [][2]int{{9, 12}}, winning)
}

func TestCandyJudge(t *testing.T) {
	for _, s := range []string{"21", "２１颗", "二十一", "最终答案：**21**", "**答案为21颗**。", "不是29，最终答案为21"} {
		verdict, answer := Judge(s)
		require.Equal(t, "correct", verdict, s)
		require.Equal(t, "21", answer)
	}
	for s, want := range map[string]string{"29": "29", "121": "121", "二十九颗糖": "29", "21颗不对，最终答案为29": "29", "21 不对，最终答案为 29": "29"} {
		verdict, answer := Judge(s)
		require.Equal(t, "wrong", verdict, s)
		require.Equal(t, want, answer)
	}
	for _, s := range []string{"21或29", "21，最终答案为29", "21不对，最终答案为21", "不是21", "21不对，29", "2 1", "2*1", "2\n1", "21.0", "021", "**21", "二一", "二十一二", "429", "502", "HTTP 200", "无法回答", strings.Repeat(" ", 513) + "21"} {
		verdict, answer := Judge(s)
		require.Equal(t, "unknown", verdict, s)
		require.Empty(t, answer)
	}
}

func TestCandyObservation(t *testing.T) {
	base := time.Date(2026, 12, 23, 15, 59, 0, 0, time.UTC)
	now := base.Add(time.Hour)
	rule := Rule{Settings: Defaults()}
	sample := func(seconds int, text string) Sample {
		return Sample{Key: fmt.Sprint(seconds), At: base.Add(time.Duration(seconds) * time.Second), Outcome: "complete", Text: text}
	}
	_, err := rule.Apply(sample(0, "29"), false, now)
	require.ErrorIs(t, err, ErrConflict)
	rule.Settings.Enabled = true
	apply := func(s Sample, manual bool) Result {
		result, err := rule.Apply(s, manual, now)
		require.NoError(t, err)
		return result
	}
	require.Equal(t, 1, apply(sample(0, "29"), false).Step)
	_, err = rule.Apply(sample(29, "29"), false, now)
	require.ErrorIs(t, err, ErrTiming)
	require.Equal(t, 2, apply(sample(30, "29"), false).Step)
	require.Equal(t, "diagnostic", apply(sample(31, "21"), true).Purpose)
	_, err = rule.Apply(sample(89, "29"), false, now)
	require.ErrorIs(t, err, ErrTiming)
	third := apply(sample(600, "29"), false)
	require.True(t, third.Confirmed)
	require.Equal(t, base, *third.EventStart)
	require.False(t, apply(sample(601, "29"), false).Confirmed)
	require.Equal(t, 3, rule.State.Wrong)
	apply(sample(602, "21"), false)
	require.Zero(t, rule.State.Wrong)
	apply(sample(603, "29"), false)
	require.Equal(t, 1, apply(sample(1204, "29"), false).Step)
	require.Equal(t, 2, apply(sample(1790, "29"), false).Step)
	require.Zero(t, rule.State.Wrong, "no time for another independent observation")
}

func TestCandyInterruptions(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct{ outcome, text, verdict string }{
		{"complete", "21", "correct"}, {"complete", "21或29", "unknown"}, {"complete", "", "availability"},
		{"auth", "29", "availability"}, {"timeout", "29", "availability"}, {"rate_limit", "29", "availability"},
		{"interrupted", "21", "availability"}, {"protocol_error", "21", "availability"}, {"http_error", "29", "availability"},
		{"refusal", "29", "unknown"}, {"mismatch", "21", "unknown"}, {"replay", "29", "unknown"}, {"retried", "29", "unknown"}, {"unverified", "29", "unknown"}, {"truncated", "29", "unknown"},
	} {
		r := Rule{Settings: Defaults()}
		r.Settings.Enabled = true
		_, err := r.Apply(Sample{Key: "first", At: now.Add(-time.Minute), Outcome: "complete", Text: "29"}, false, now)
		require.NoError(t, err)
		got, err := r.Apply(Sample{Key: "second", At: now, Outcome: tc.outcome, Text: tc.text}, false, now)
		require.NoError(t, err)
		require.Equal(t, tc.verdict, got.Verdict, tc.outcome)
		require.Zero(t, r.State.Wrong)
		require.Equal(t, tc.verdict == "availability", r.State.Next != nil)
	}
}

func TestCandyBounds(t *testing.T) {
	b := Budget{Revision: 1, DailyMicros: 10000000, RoutineMicros: 7000000}
	require.True(t, b.Valid())
	b.DailyMicros++
	require.False(t, b.Valid())
	b.DailyMicros = 6999999
	require.False(t, b.Valid())
	settings := Defaults()
	require.True(t, settings.Valid())
	settings.FirstSeconds = 540
	require.False(t, settings.Valid())
}
