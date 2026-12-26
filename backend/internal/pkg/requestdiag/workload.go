package requestdiag

import (
	"hash/maphash"
	"strings"
)

// Retain the raw execution choices only as ephemeral, keyed fingerprints.
// Two different values coalesced into the same reporting bucket must not pair.
type executionProfile struct {
	verified                             bool
	requested, effective, sent, observed uint64
}

func choiceHash(s *string) uint64 {
	if s == nil {
		return 0
	}
	return maphash.String(observationSeed, *s)
}

type accountAdmission struct {
	account       int64
	active, limit int
}

// AccountSlot records occupancy at the atomic grant, including this request.
// Never publish the account identifier or use a different account's grant.
func (d *Trace) AccountSlot(account int64, active, limit int) {
	if d == nil || account <= 0 || active <= 0 || limit <= 0 {
		return
	}
	d.mu.Lock()
	d.admission = accountAdmission{account, active, limit}
	d.mu.Unlock()
}

// Workload uses allowlisted labels and numeric measurements only.
type Workload struct {
	InputTokens     *int   `json:"input_tokens,omitempty"`
	UncachedTokens  *int   `json:"uncached_tokens,omitempty"`
	AccountActive   int    `json:"account_active,omitempty"`
	AccountLimit    int    `json:"account_limit,omitempty"`
	Model           string `json:"model"`
	RequestedEffort string `json:"requested_effort"`
	Effort          string `json:"effort"`
	Tier            string `json:"tier"`
	ObservedTier    string `json:"observed_tier"`
	Input           string `json:"input"`
	Output          string `json:"output"`
	Read            string `json:"read"`
	Creation        string `json:"creation"`
	Ratio           string `json:"ratio"`
	Stream          bool   `json:"stream"`
}

func label(value string, allowed ...string) string {
	if value == "" {
		return "unknown"
	}
	if len(value) <= 32 {
		for _, s := range allowed {
			if strings.EqualFold(value, s) {
				return s
			}
		}
	}
	return "other"
}

func effort(v *string) string {
	if v == nil {
		return "unknown"
	}
	return label(*v, "none", "minimal", "low", "medium", "high", "xhigh", "max")
}

func tier(v *string) string {
	if v == nil {
		return "unknown"
	}
	return label(*v, "auto", "default", "flex", "priority", "scale", "ultrafast")
}

func tokens(n int) string {
	switch {
	case n < 0:
		return "unknown"
	case n == 0:
		return "0"
	case n < 1000:
		return "lt1k"
	case n < 8000:
		return "1-8k"
	case n < 32000:
		return "8-32k"
	case n < 128000:
		return "32-128k"
	case n < 256000:
		return "128-256k"
	default:
		return "ge256k"
	}
}

func cacheRatio(input, read int) string {
	if input <= 0 || read < 0 || read > input {
		return "unknown"
	}
	ratio := float64(read) / float64(input)
	switch {
	case read == 0:
		return "0"
	case ratio < .5:
		return "lt50"
	case ratio < .9:
		return "50-90"
	default:
		return "ge90"
	}
}

// Negative counters mean unreported. Only unambiguous HTTP exchanges with
// one completed write can be compared across upstream accounts.
func (d *Trace) Workload(accountID int64, model string, requested, effective, sent *string, observed string, stream bool, input, output, read, creation int, responseModel ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.report.SingleSendMatches(accountID) {
		return
	}
	a := d.report.Attempts[0]
	if a.Status != 200 || a.Connections != 1 || a.WriteError || a.WaitHeaderMS == nil {
		return
	}
	if model != "" {
		d.model = maphash.String(observationSeed, model)
	}
	if len(responseModel) == 1 && responseModel[0] != "" {
		d.responseModel = maphash.String(observationSeed, responseModel[0])
	}
	d.report.Workload = &Workload{
		Model: label(model, "gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6.1-sol",
			"gpt-6-sol", "gpt-6-luna", "gpt-6-astra", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "gpt-5.5", "gpt-5.5-pro",
			"gpt-5.4", "gpt-5.4-mini", "gpt-5.3-codex", "gpt-5.3-codex-spark", "gpt-5.2", "gpt-5.2-codex", "codex-auto-review"),
		RequestedEffort: effort(requested), Effort: effort(effective), Tier: tier(sent), ObservedTier: tier(&observed), Stream: stream,
		Input: tokens(input), Output: tokens(output), Read: tokens(read), Creation: tokens(creation), Ratio: cacheRatio(input, read),
	}
	// Normalization can collapse unsupported effort and response tiers to nil
	// or "". An omitted request tier is valid (explicit tiers are validated
	// at ingress), but always require an actual reported upstream tier.
	w := d.report.Workload
	known := func(s string) bool { return s != "unknown" && s != "other" }
	d.profile = executionProfile{
		verified:  known(w.RequestedEffort) && known(w.Effort) && known(w.ObservedTier) && (sent == nil || known(w.Tier)),
		requested: choiceHash(requested), effective: choiceHash(effective), sent: choiceHash(sent), observed: choiceHash(&observed),
	}
	if input > 0 {
		w.InputTokens = &input
	}
	if read >= 0 && read <= input && input > 0 {
		d.cache = new(int(float64(read) / float64(input) * 10000))
		d.report.Workload.UncachedTokens = new(input - read)
	}
	if d.admission.account == accountID {
		d.report.Workload.AccountActive = d.admission.active
		d.report.Workload.AccountLimit = d.admission.limit
	}
}
