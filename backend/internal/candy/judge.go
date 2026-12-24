// Package candy grades offline observations. It has no upstream or scheduling dependencies.
package candy

import (
	"regexp"
	"strconv"
	"strings"
)

const Version = "candy-v1"

const Prompt = `袋中有三种口味的糖，数量如下。凭手感能分辨形状，不能分辨口味。取之前可以决定两种形状各取多少颗。

| 形状 | 苹果 | 桃子 | 西瓜 |
|---|---:|---:|---:|
| 圆形 | 7 | 9 | 8 |
| 五角星形 | 7 | 6 | 4 |

最少共取多少颗，才能保证其中有一颗苹果味和一颗桃子味的糖，且这两颗形状不同？只输出最终整数，不要解释。`

var (
	conclusion = regexp.MustCompile(`^(最终答案|最终结论|答案|结论|答)\s*(是|为)?\s*[:：]?\s*(.+)$`)
	rejected   = regexp.MustCompile(`^(.+?)(不对|错误|不正确|是错的)$`)
	integer    = regexp.MustCompile(`^(0|[1-9][0-9]{0,2})$`)
	chinese    = chineseNumbers()
)

func chineseNumbers() map[string]string {
	digits := []rune("零一二三四五六七八九")
	values := make(map[string]string, 100)
	for n := 0; n < 100; n++ {
		var s string
		if n >= 20 {
			s = string(digits[n/10])
		}
		if n >= 10 {
			s += "十"
		}
		if n < 10 || n%10 != 0 {
			s += string(digits[n%10])
		}
		values[s] = strconv.Itoa(n)
	}
	return values
}

func unwrap(s string) string {
	s = strings.TrimSpace(s)
	for _, mark := range []string{"**", "__", "`"} {
		if len(s) > 2*len(mark) && strings.HasPrefix(s, mark) && strings.HasSuffix(s, mark) {
			return strings.TrimSpace(s[len(mark) : len(s)-len(mark)])
		}
	}
	return s
}

func number(s string) string {
	s = unwrap(s)
	for _, unit := range []string{"颗糖果", "颗糖", "颗", "粒", "个"} {
		if strings.HasSuffix(s, unit) {
			s = unwrap(strings.TrimSuffix(s, unit))
			break
		}
	}
	if !integer.MatchString(s) {
		return chinese[s]
	}
	// Treat a bare HTTP status as ambiguous, never as an intelligence failure.
	if len(s) == 3 && s[0] >= '2' && s[0] <= '5' {
		return ""
	}
	return s
}

// Judge accepts a single integer, optionally preceded by an explicitly rejected answer.
// Never remove separators between digits or retain ambiguous text.
func Judge(text string) (verdict, answer string) {
	if len(text) > 512 {
		return "unknown", ""
	}
	s := strings.Map(func(r rune) rune {
		if r >= '０' && r <= '９' {
			return '0' + r - '０'
		}
		return r
	}, text)
	s = unwrap(strings.TrimSuffix(strings.TrimSpace(s), "。"))
	var old string
	if i := strings.IndexAny(s, "，,；;。\n"); i >= 0 {
		left := strings.TrimSpace(s[:i])
		if after, ok := strings.CutPrefix(left, "不是"); ok {
			old = number(after)
		} else if parts := rejected.FindStringSubmatch(left); parts != nil {
			old = number(parts[1])
		}
		if old == "" {
			return "unknown", ""
		}
		s = strings.TrimLeft(s[i:], "，,；;。\n\r \t")
	}
	if parts := conclusion.FindStringSubmatch(s); parts != nil {
		s = parts[3]
	} else if old != "" {
		return "unknown", ""
	}
	answer = number(s)
	switch {
	case answer == "" || answer == old:
		return "unknown", ""
	case answer == "21":
		return "correct", answer
	default:
		return "wrong", answer
	}
}
