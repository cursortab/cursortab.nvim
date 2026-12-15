// Package config is the session configuration a frontend sends in
// initialize. The frontend sets only the options its user chose; Parse fills
// in the defaults, some of which depend on the provider type.
package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"cursortab/types"
)

type Session struct {
	ContributeData bool     `json:"contribute_data"` // Send anonymous completion metrics to the public dataset
	LogLevel       string   `json:"log_level"`
	Behavior       Behavior `json:"behavior"`
	Provider       Provider `json:"provider"`
}

type Behavior struct {
	IdleCompletionDelay int              `json:"idle_completion_delay"` // in milliseconds, -1 to disable
	TextChangeDebounce  int              `json:"text_change_debounce"`  // in milliseconds, -1 to disable
	EditCommitDelay     int              `json:"edit_commit_delay"`     // in milliseconds of no typing before the edits join the history, -1 to wait for insert leave
	MaxVisibleLines     int              `json:"max_visible_lines"`     // per completion, 0 to disable
	CursorPrediction    CursorPrediction `json:"cursor_prediction"`
	DisabledIn          []string         `json:"disabled_in"` // Syntax scopes without completions, such as "comment"
	CompleteInInsert    bool             `json:"complete_in_insert"`
	CompleteInNormal    bool             `json:"complete_in_normal"`
}

type CursorPrediction struct {
	Enabled            bool `json:"enabled"`             // Show jump indicators after completions
	AutoAdvance        bool `json:"auto_advance"`        // Jump to the last line of a completion without changes
	ProximityThreshold int  `json:"proximity_threshold"` // Min lines apart for a jump, 0 to disable
}

type Provider struct {
	Type                 string                `json:"type"`
	URL                  string                `json:"url"`
	APIKey               string                `json:"api_key,omitempty"` // Read by the frontend from the environment
	Model                string                `json:"model"`
	Temperature          float64               `json:"temperature"`
	ContextSize          int                   `json:"context_size"`     // Max tokens of the current file around the cursor; 0 for the types that ignore it
	MaxTokens            int                   `json:"max_tokens"`       // Max tokens to generate
	MaxPromptBytes       int                   `json:"max_prompt_bytes"` // Sweep: entire serialized prompt; 0 for no limit
	TopK                 int                   `json:"top_k"`
	TopP                 float64               `json:"top_p"`              // 0 leaves the provider default
	CompletionTimeout    int                   `json:"completion_timeout"` // in milliseconds
	MaxDiffHistoryTokens int                   `json:"max_diff_history_tokens"`
	CompletionPath       string                `json:"completion_path"`
	FIMTokens            *types.FIMTokenConfig `json:"fim_tokens,omitempty"` // nil: the prompt+suffix format
}

func defaults() Session {
	return Session{
		LogLevel: "info",
		Behavior: Behavior{
			IdleCompletionDelay: 50,
			TextChangeDebounce:  50,
			EditCommitDelay:     -1,
			MaxVisibleLines:     12,
			CursorPrediction:    CursorPrediction{Enabled: true, AutoAdvance: true, ProximityThreshold: 2},
			DisabledIn:          []string{},
			CompleteInInsert:    true,
			CompleteInNormal:    true,
		},
		Provider: Provider{
			Type:                 string(types.ProviderTypeInline),
			URL:                  "http://localhost:8000",
			MaxTokens:            512,
			TopK:                 50,
			CompletionTimeout:    5000,
			MaxDiffHistoryTokens: 512,
			CompletionPath:       "/v1/completions",
		},
	}
}

// typeDefaults are the defaults of the provider types that differ from the
// global ones.
var typeDefaults = map[types.ProviderType]struct{ contextSize, maxTokens int }{
	types.ProviderTypeInline: {contextSize: 1024, maxTokens: 64},
	types.ProviderTypeFIM:    {contextSize: 1024, maxTokens: 128},
	types.ProviderTypeZeta21: {contextSize: 1024},
	types.ProviderTypeZeta2:  {contextSize: 1024},
}

// rewritesWindow are the provider types that rewrite their whole window:
// their context_size defaults to max_tokens, so that the answer can cover it.
var rewritesWindow = map[types.ProviderType]bool{
	types.ProviderTypeSweep: true,
	types.ProviderTypeZeta:  true,
}

// windowedProviders send a window of the current file around the cursor,
// bounded by context_size. The others ignore context_size.
var windowedProviders = map[types.ProviderType]bool{
	types.ProviderTypeInline: true,
	types.ProviderTypeFIM:    true,
	types.ProviderTypeSweep:  true,
	types.ProviderTypeZeta:   true,
	types.ProviderTypeZeta2:  true,
	types.ProviderTypeZeta21: true,
}

var providerTypes = []string{
	string(types.ProviderTypeInline),
	string(types.ProviderTypeFIM),
	string(types.ProviderTypeSweep),
	string(types.ProviderTypeZeta21),
	string(types.ProviderTypeZeta2),
	string(types.ProviderTypeZeta),
	string(types.ProviderTypeCopilot),
	string(types.ProviderTypeWindsurf),
	string(types.ProviderTypeMercuryAPI),
}

var logLevels = []string{"trace", "debug", "info", "warn", "error"}

// chosen are the options whose defaults depend on others, as the frontend
// sent them: nil when it left them out.
type chosen struct {
	Provider struct {
		ContextSize *int `json:"context_size"`
		MaxTokens   *int `json:"max_tokens"`
		FIMTokens   *struct {
			RepoName *string `json:"repo_name"`
			FileSep  *string `json:"file_sep"`
		} `json:"fim_tokens"`
	} `json:"provider"`
}

// Parse returns the session config that raw sets over the defaults. It
// fails on an unknown option or an invalid value.
func Parse(raw json.RawMessage) (Session, error) {
	config := defaults()
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if err := checkKeys(raw, reflect.TypeFor[Session](), ""); err != nil {
		return config, err
	}
	var set chosen
	if err := json.Unmarshal(raw, &config); err != nil {
		return config, fmt.Errorf("invalid session config: %w", err)
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		return config, fmt.Errorf("invalid session config: %w", err)
	}

	p := &config.Provider
	typ := types.ProviderType(p.Type)
	if set.Provider.MaxTokens == nil && typeDefaults[typ].maxTokens != 0 {
		p.MaxTokens = typeDefaults[typ].maxTokens
	}
	if set.Provider.ContextSize == nil {
		p.ContextSize = typeDefaults[typ].contextSize
		if rewritesWindow[typ] {
			p.ContextSize = p.MaxTokens
		}
	}
	// Qwen models (Qwen2.5-Coder, Qwen3.5) take repo-level tokens: configured
	// fim_tokens that set neither repo_name nor file_sep get them.
	if fim := set.Provider.FIMTokens; fim != nil && fim.RepoName == nil && fim.FileSep == nil &&
		strings.Contains(strings.ToLower(p.Model), "qwen") {
		p.FIMTokens.RepoName = "<|repo_name|>"
		p.FIMTokens.FileSep = "<|file_sep|>"
	}
	return config, config.Validate()
}

// Validate checks that the config has valid values.
func (c *Session) Validate() error {
	if err := validateEnum(c.LogLevel, "log_level", logLevels); err != nil {
		return err
	}
	if err := validateEnum(c.Provider.Type, "provider.type", providerTypes); err != nil {
		return err
	}
	checks := []struct {
		bad   bool
		field string
		value any
		rule  string
	}{
		{c.Behavior.IdleCompletionDelay < -1, "behavior.idle_completion_delay", c.Behavior.IdleCompletionDelay, "must be >= -1"},
		{c.Behavior.TextChangeDebounce < -1, "behavior.text_change_debounce", c.Behavior.TextChangeDebounce, "must be >= -1"},
		{c.Behavior.EditCommitDelay < -1, "behavior.edit_commit_delay", c.Behavior.EditCommitDelay, "must be >= -1"},
		{c.Behavior.MaxVisibleLines < 0, "behavior.max_visible_lines", c.Behavior.MaxVisibleLines, "must be >= 0"},
		{c.Behavior.CursorPrediction.ProximityThreshold < 0, "behavior.cursor_prediction.proximity_threshold", c.Behavior.CursorPrediction.ProximityThreshold, "must be >= 0"},
		{c.Provider.Temperature < 0, "provider.temperature", c.Provider.Temperature, "must be >= 0"},
		{windowedProviders[types.ProviderType(c.Provider.Type)] && c.Provider.ContextSize <= 0, "provider.context_size", c.Provider.ContextSize, "must be > 0"},
		{c.Provider.MaxTokens < 1, "provider.max_tokens", c.Provider.MaxTokens, "must be > 0"},
		{c.Provider.MaxPromptBytes < 0, "provider.max_prompt_bytes", c.Provider.MaxPromptBytes, "must be >= 0"},
		{c.Provider.MaxPromptBytes > 0 && c.Provider.Type != string(types.ProviderTypeSweep), "provider.max_prompt_bytes", c.Provider.MaxPromptBytes, "only applies to sweep"},
		{c.Provider.TopK < 0, "provider.top_k", c.Provider.TopK, "must be >= 0"},
		{c.Provider.TopP < 0 || c.Provider.TopP > 1, "provider.top_p", c.Provider.TopP, "must be between 0 and 1"},
		{c.Provider.CompletionTimeout < 0, "provider.completion_timeout", c.Provider.CompletionTimeout, "must be >= 0"},
		{c.Provider.MaxDiffHistoryTokens < 0, "provider.max_diff_history_tokens", c.Provider.MaxDiffHistoryTokens, "must be >= 0"},
		{!strings.HasPrefix(c.Provider.CompletionPath, "/"), "provider.completion_path", c.Provider.CompletionPath, "must start with /"},
	}
	for _, check := range checks {
		if check.bad {
			return fmt.Errorf("invalid %s %v: %s", check.field, check.value, check.rule)
		}
	}
	// Absent fim_tokens select the prompt+suffix format; set ones need all
	// three tokens.
	if t := c.Provider.FIMTokens; t != nil {
		for _, token := range []struct{ name, value string }{{"prefix", t.Prefix}, {"suffix", t.Suffix}, {"middle", t.Middle}} {
			if token.value == "" {
				return fmt.Errorf("invalid provider.fim_tokens.%s: must be non-empty", token.name)
			}
		}
	}
	return nil
}

// ProviderConfig is the config of the provider, built with the server
// version.
func (p Provider) ProviderConfig(version string) *types.ProviderConfig {
	return &types.ProviderConfig{
		URL:               p.URL,
		APIKey:            p.APIKey,
		Model:             p.Model,
		Temperature:       p.Temperature,
		ContextSize:       p.ContextSize,
		MaxTokens:         p.MaxTokens,
		MaxPromptBytes:    p.MaxPromptBytes,
		TopK:              p.TopK,
		TopP:              p.TopP,
		CompletionPath:    p.CompletionPath,
		FIMTokens:         p.FIMTokens,
		CompletionTimeout: p.CompletionTimeout,
		Version:           version,
	}
}

func validateEnum(value, field string, valid []string) error {
	if slices.Contains(valid, value) {
		return nil
	}
	return fmt.Errorf("invalid %s %q: must be one of %s", field, value, strings.Join(valid, ", "))
}

// checkKeys fails on the first key of the JSON object raw, in key order,
// that the struct type t has no field for, and recurses into the fields of
// struct type. Values of the wrong type are left to the decoding.
func checkKeys(raw json.RawMessage, t reflect.Type, path string) error {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return nil
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		field, ok := fieldOf(t, key)
		if !ok {
			return fmt.Errorf("unknown option %s%s", path, key)
		}
		if field.Kind() == reflect.Pointer {
			field = field.Elem()
		}
		if field.Kind() == reflect.Struct {
			if err := checkKeys(object[key], field, path+key+"."); err != nil {
				return err
			}
		}
	}
	return nil
}

// fieldOf returns the type of the field of struct type t that JSON names key.
func fieldOf(t reflect.Type, key string) (reflect.Type, bool) {
	for i := range t.NumField() {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == key {
			return field.Type, true
		}
	}
	return nil, false
}
