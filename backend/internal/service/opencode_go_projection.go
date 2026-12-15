package service

import (
	"errors"
	"maps"
	"math"
	"strings"
	"time"
)

var ErrOpenCodeGoUsageStale = errors.New("stale opencode go usage observation")

func OpenCodeGoSchedulingExtraKeys() [7]string {
	return [7]string{
		cnExtraKey(PlatformOpenCodeGo, cnExtraSuffix5hUsed), cnExtraKey(PlatformOpenCodeGo, cnExtraSuffix5hReset),
		cnExtraKey(PlatformOpenCodeGo, cnExtraSuffixWeeklyUsed), cnExtraKey(PlatformOpenCodeGo, cnExtraSuffixWeeklyReset),
		cnExtraKey(PlatformOpenCodeGo, cnExtraSuffixMonthlyUsed), cnExtraKey(PlatformOpenCodeGo, cnExtraSuffixMonthlyReset),
		cnExtraKey(PlatformOpenCodeGo, cnExtraSuffixUsageUpdated),
	}
}

func stripOpenCodeGoSchedulingExtra(extra map[string]any) {
	for _, key := range OpenCodeGoSchedulingExtraKeys() {
		delete(extra, key)
	}
}

func openCodeGoValidTiers(data *OpenCodeGoUsageData, now time.Time) []CNQuotaTier {
	if data == nil {
		return nil
	}
	var tiers []CNQuotaTier
	for _, entry := range []struct {
		name   string
		window OpenCodeGoUsageWindow
	}{{"5h", data.Rolling}, {"weekly", data.Weekly}, {"monthly", data.Monthly}} {
		window := entry.window
		switch strings.ToLower(strings.TrimSpace(window.Status)) {
		case "", "ok", "limited", "exhausted", "limit_reached":
		default:
			continue
		}
		if !window.ResetsAt.After(now) || math.IsNaN(window.Percent) || math.IsInf(window.Percent, 0) || window.Percent < 0 || window.Percent > 100 {
			continue
		}
		tiers = append(tiers, CNQuotaTier{Window: entry.name, UsedPercent: window.Percent, ResetAt: window.ResetsAt.UTC().Format(time.RFC3339Nano)})
	}
	return tiers
}

func openCodeGoProjection(tiers []CNQuotaTier, fetched time.Time) map[string]any {
	if len(tiers) == 0 || fetched.IsZero() {
		return nil
	}
	extra := cnQuotaExtraUpdates(PlatformOpenCodeGo, tiers, fetched)
	extra[cnExtraKey(PlatformOpenCodeGo, cnExtraSuffixUsageUpdated)] = fetched.UTC().Format(time.RFC3339Nano)
	return extra
}

func OpenCodeGoSchedulingExtra(snapshot *OpenCodeGoUsageSnapshot) map[string]any {
	if snapshot == nil || snapshot.Status != OpenCodeGoUsageStatusOK || snapshot.Data == nil || snapshot.FetchedAt == nil || snapshot.FetchedAt.IsZero() {
		return nil
	}
	if snapshot.projectedWindows != nil {
		return maps.Clone(snapshot.projectedWindows)
	}
	return openCodeGoProjection(openCodeGoValidTiers(snapshot.Data, *snapshot.FetchedAt), *snapshot.FetchedAt)
}

func mergeOpenCodeGoWindows(previous *OpenCodeGoUsageSnapshot, data *OpenCodeGoUsageData, tiers []CNQuotaTier) *OpenCodeGoUsageData {
	var merged OpenCodeGoUsageData
	if previous != nil && previous.Data != nil {
		merged = *previous.Data
	}
	for _, tier := range tiers {
		switch tier.Window {
		case "5h":
			merged.Rolling = data.Rolling
		case "weekly":
			merged.Weekly = data.Weekly
		case "monthly":
			merged.Monthly = data.Monthly
		}
	}
	return &merged
}
