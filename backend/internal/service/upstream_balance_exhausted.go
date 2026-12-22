package service

import (
	"strings"

	"github.com/tidwall/gjson"
)

var upstreamBalanceExhaustedPhrases = []string{
	"余额不足", "余额已用尽", "余额耗尽", "账户欠费", "账号欠费", "用户额度不足", "额度已用尽",
	"insufficient balance", "insufficient credit balance", "insufficient account balance", "insufficient user balance",
	"insufficient user quota", "insufficient_quota", "credit balance is too low",
	"balance is insufficient", "balance has been exhausted", "balance depleted",
	"not enough balance", "balance is not enough", "no enough balance",
}

// 会自动恢复的周期性额度，不能当成欠费永久摘号。
var upstreamPeriodicQuotaPhrases = []string{
	"周额度", "周限额", "周使用额度", "日额度", "月额度", "weekly", "daily", "monthly",
}

// isUpstreamBalanceExhaustedBody 判断上游错误体是否表示账号余额/额度耗尽。
// 只看结构化错误的 code/type/message，不扫全文，避免回显的请求内容误触发。
func isUpstreamBalanceExhaustedBody(body []byte) bool {
	if len(body) == 0 || len(body) > 32*1024 || !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.ParseBytes(body)
	message := root.Get("error.message").String()
	if message == "" && root.Get("error").Type == gjson.String {
		message = root.Get("error").String()
	}
	if message == "" {
		message = root.Get("message").String()
	}
	message = strings.ToLower(message)
	for _, phrase := range upstreamPeriodicQuotaPhrases {
		if strings.Contains(message, phrase) {
			return false
		}
	}
	for _, path := range []string{"error.code", "error.type", "code"} {
		switch strings.ToLower(root.Get(path).String()) {
		case "insufficient_balance", "balance_not_enough", "insufficient_credit", "credit_balance_too_low",
			"account_balance_insufficient", "balance_exhausted", "insufficient_quota", "insufficient_user_quota":
			return true
		}
	}
	for _, phrase := range upstreamBalanceExhaustedPhrases {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}
