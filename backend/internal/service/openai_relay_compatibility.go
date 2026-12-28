package service

import (
	"context"
	"errors"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type openAICompactionRequirement struct {
	history  bool
	generate bool
}

// WithOpenAICompactionRequirement also covers native v2 generation, where the
// request path is /responses and the legacy compact selector is intentionally off.
func WithOpenAICompactionRequirement(ctx context.Context, body []byte, generate bool) context.Context {
	requirement := openAICompactionRequirement{OpenAIInputCarriesCompaction(body), generate}
	if !requirement.history && !generate {
		return ctx
	}
	return context.WithValue(ctx, openAICompactionRequirement{}, requirement)
}

func (a *Account) acceptsRequestCompaction(ctx context.Context, compact bool) bool {
	var req openAICompactionRequirement
	if ctx != nil {
		req, _ = ctx.Value(openAICompactionRequirement{}).(openAICompactionRequirement)
	}
	req.generate = req.generate || compact
	return a.acceptsCompaction(req)
}

func (a *Account) acceptsCompaction(req openAICompactionRequirement) bool {
	if a == nil || !a.IsOpenAIApiKey() {
		return true
	}
	switch a.Extra["openai_apikey_compaction_mode"] {
	case "input_only":
		return !req.generate
	case "unsupported":
		return !req.history && !req.generate
	}
	return true
}

func applyOpenAIAPIKeyCompatibility(account *Account, body []byte, compact bool) ([]byte, error) {
	if account == nil || !account.IsOpenAIApiKey() {
		return body, nil
	}
	if mode := account.Extra["openai_apikey_compaction_mode"]; mode == "input_only" || mode == "unsupported" {
		if !account.acceptsCompaction(openAICompactionRequirement{OpenAIInputCarriesCompaction(body), compact || HasCompactionTriggerInInput(body)}) {
			return nil, errors.New("selected account does not support this compaction request")
		}
	}
	mode, _ := account.Extra["openai_apikey_prompt_cache_mode"].(string)
	if mode != "implicit" && mode != "legacy" {
		return body, nil
	}
	next, changed, err := removeOpenAIResponsesAllPromptCacheBreakpoints(body)
	if err != nil {
		return nil, err
	}
	options := gjson.GetBytes(next, "prompt_cache_options")
	if mode == "legacy" {
		if options.Exists() {
			return sjson.DeleteBytes(next, "prompt_cache_options")
		}
		return next, nil
	}
	if options.Exists() || changed {
		// Keep TTL and other supported options when shifting to implicit caching.
		return sjson.SetBytes(next, "prompt_cache_options.mode", "implicit")
	}
	return next, nil
}
