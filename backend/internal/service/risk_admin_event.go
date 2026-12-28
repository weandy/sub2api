package service

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

type RiskAdminEvent struct {
	LogID          int64
	UserID         int64
	Kind           string
	CreatedAt      time.Time
	AutoBan        bool
	Observed       bool
	Category       string
	Score          float64
	HasScore       bool
	ViolationCount int
	BanThreshold   int
}

func (s *ContentModerationService) SetRiskAdminNotifier(enqueue func(RiskAdminEvent)) {
	if s == nil {
		return
	}
	if enqueue == nil {
		s.riskAdminNotifier.Store(nil)
		return
	}
	s.riskAdminNotifier.Store(&enqueue)
}

func (s *ContentModerationService) notifyRiskAdmin(log *ContentModerationLog, cfg *ContentModerationConfig, autoBan, trusted bool) {
	enqueue := s.riskAdminNotifier.Load()
	if enqueue == nil || trusted || log == nil || !log.Flagged || log.ID <= 0 || log.CreatedAt.IsZero() {
		return
	}
	if log.Mode == ContentModerationModeCyberLogOnly || (log.Mode == ContentModerationModeRiskControlLogOnly && log.Action != ContentModerationActionImageSafety) {
		return
	}
	event := RiskAdminEvent{LogID: log.ID, CreatedAt: log.CreatedAt.UTC(), AutoBan: autoBan}
	if log.UserID != nil && *log.UserID > 0 {
		event.UserID = *log.UserID
	}
	switch log.Action {
	case ContentModerationActionAllow, ContentModerationActionBlock:
		event.Observed = log.Action == ContentModerationActionAllow
		if event.Observed && log.Mode != ContentModerationModeObserve {
			return
		}
		event.Kind = "engine"
		for _, category := range contentModerationCategoryOrder {
			if log.HighestCategory == category {
				event.Category = category
				break
			}
		}
		_, scored := log.CategoryScores[log.HighestCategory]
		if log.HighestScore >= 0 && log.HighestScore <= 1 && (log.HighestScore > 0 || scored) {
			event.Score, event.HasScore = log.HighestScore, true
		}
	case ContentModerationActionKeywordBlock:
		event.Kind = "keyword"
	case ContentModerationActionHashBlock:
		event.Kind = "hash"
	case ContentModerationActionCyberPolicy, ContentModerationActionOpenAISafety, ContentModerationActionImageSafety:
		event.Kind = log.Action
	default:
		return
	}
	if log.ViolationCount > 0 && cfg != nil && cfg.ViolationWindowHours > 0 && event.Kind != "hash" && event.Kind != ContentModerationActionImageSafety {
		event.ViolationCount = log.ViolationCount
		if cfg.AutoBanEnabled && cfg.BanThreshold > 0 {
			event.BanThreshold = cfg.BanThreshold
		}
	}
	defer func() {
		if recover() != nil {
			slog.Error("content_moderation.admin_enqueue_failed", "kind", event.Kind)
		}
	}()
	(*enqueue)(event)
}

type riskAdminMessage struct {
	title, source, action      string
	logID, userID, triggeredAt string
	category, score            string
	count, threshold           string
	reviewURL                  string
}

var riskAdminCategoryLabels = map[string]string{
	"harassment":             "骚扰",
	"harassment/threatening": "威胁性骚扰",
	"hate":                   "仇恨",
	"hate/threatening":       "威胁性仇恨",
	"illicit":                "违法行为",
	"illicit/violent":        "暴力违法行为",
	"self-harm":              "自伤",
	"self-harm/intent":       "自伤意图",
	"self-harm/instructions": "自伤指导",
	"sexual":                 "色情内容",
	"sexual/minors":          "涉及未成年人的色情内容",
	"violence":               "暴力内容",
	"violence/graphic":       "血腥暴力",
}

func (event RiskAdminEvent) message(locale string, highlightBan bool) riskAdminMessage {
	localize := func(chinese, english string) string {
		if locale == notificationEmailLocaleChinese {
			return chinese
		}
		return english
	}
	var message riskAdminMessage
	if event.LogID <= 0 || event.CreatedAt.IsZero() {
		return message
	}
	message.action = localize("已拦截", "Blocked")
	switch event.Kind {
	case "engine":
		message.source = localize("审核引擎命中", "Moderation engine hit")
		if event.Observed {
			message.action = localize("观察命中，已放行", "Allowed in observe mode")
		}
		if label, ok := riskAdminCategoryLabels[event.Category]; ok {
			message.category = localize(label, event.Category)
		}
		if event.HasScore && event.Score >= 0 && event.Score <= 1 {
			message.score = fmt.Sprintf("%.2f%%", event.Score*100)
		}
	case "keyword":
		message.source = localize("关键词拦截", "Keyword match")
	case "hash":
		message.source = localize("哈希拦截", "Hash match")
	case ContentModerationActionOpenAISafety:
		message.source = localize("上游安全拒绝", "Upstream safety policy")
		message.action = localize("上游拒绝", "Rejected upstream")
	case ContentModerationActionCyberPolicy:
		message.source = localize("网络安全策略拒绝", "Cybersecurity policy")
		message.action = localize("上游拒绝", "Rejected upstream")
	case ContentModerationActionImageSafety:
		message.source = localize("图片安全拒绝", "Image safety policy")
		message.action = localize("上游拒绝，仅留证", "Rejected upstream, evidence only")
	default:
		return riskAdminMessage{}
	}
	message.title = message.source
	if event.Kind == "engine" && event.Observed {
		message.title = localize("观察模式命中", "Observe mode hit")
	}
	if event.AutoBan {
		message.action += localize("，账户已自动封禁", ". Account automatically disabled")
		if highlightBan {
			message.title = localize("用户已自动封禁", "Account automatically disabled")
		}
	}
	message.logID = strconv.FormatInt(event.LogID, 10)
	message.triggeredAt = event.CreatedAt.UTC().Format(time.RFC3339)
	if event.UserID > 0 {
		message.userID = strconv.FormatInt(event.UserID, 10)
	}
	if event.ViolationCount > 0 && event.Kind != "hash" && event.Kind != ContentModerationActionImageSafety {
		message.count = strconv.Itoa(event.ViolationCount)
		if event.BanThreshold > 0 {
			message.threshold = strconv.Itoa(event.BanThreshold)
		}
	}
	return message
}

func (event RiskAdminEvent) EmailInput(locale, recipient, reviewURL string, highlightBan bool) NotificationEmailSendInput {
	locale = normalizeNotificationLocale(locale)
	message := event.message(locale, highlightBan)
	message.reviewURL = reviewURL
	return NotificationEmailSendInput{
		Event:          NotificationEmailEventContentModerationAdminAlert,
		Locale:         locale,
		RecipientEmail: recipient,
		riskAdmin:      &message,
	}
}

func (event RiskAdminEvent) TelegramText(highlightBan bool) string {
	message := event.message(notificationEmailLocaleChinese, highlightBan)
	if message.logID == "" {
		return ""
	}
	lines := []string{message.title + " #" + message.logID, "时间：" + message.triggeredAt}
	if message.userID != "" {
		lines = append(lines, "用户 ID："+message.userID)
	}
	if message.title != message.source {
		lines = append(lines, "来源："+message.source)
	}
	lines = append(lines, "处置："+message.action)
	if message.category != "" {
		lines = append(lines, "类别："+message.category)
	}
	if message.score != "" {
		lines = append(lines, "评分："+message.score)
	}
	if message.count != "" {
		count := message.count
		if message.threshold != "" {
			count += " / " + message.threshold
		}
		lines = append(lines, "窗口内违规："+count)
	}
	return strings.Join(lines, "\n")
}
