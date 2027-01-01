package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

const scrubPlaceholder = "[Filtered]"

const (
	MaxScrubPatterns   = 20
	MaxScrubPatternLen = 200
)

// ValidateScrubPatternsJSON validates scrub_patterns as a client sent them. On top of
// ValidateScrubPatterns it requires enabled: a pattern without it counts as off, so
// the client would believe that scrubbing is on. The error is meant for the client.
func ValidateScrubPatternsJSON(raw json.RawMessage) error {
	var sent []struct {
		ScrubPattern
		Enabled *bool `json:"enabled"` // shadows ScrubPattern.Enabled, nil when missing
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return errors.New("invalid scrub_patterns")
	}
	patterns := make([]ScrubPattern, len(sent))
	for i, p := range sent {
		if p.Enabled == nil {
			return fmt.Errorf("pattern %q must set enabled to true or false", p.Name)
		}
		patterns[i] = p.ScrubPattern
		patterns[i].Enabled = *p.Enabled
	}
	return ValidateScrubPatterns(patterns)
}

// ValidateScrubPatterns rejects a pattern list that would be unsafe to store or would
// silently filter nothing: too many entries, an unknown builtin name, or a custom
// pattern that is empty, exceeds MaxScrubPatternLen or does not compile.
func ValidateScrubPatterns(patterns []ScrubPattern) error {
	if len(patterns) > MaxScrubPatterns {
		return fmt.Errorf("too many scrub patterns: maximum %d", MaxScrubPatterns)
	}
	for _, p := range patterns {
		if p.Builtin {
			if _, ok := builtinPatterns[p.Name]; !ok {
				return fmt.Errorf("unknown builtin pattern %q", p.Name)
			}
			continue
		}
		if p.Pattern == "" {
			return fmt.Errorf("pattern %q is empty; set builtin to use a builtin pattern", p.Name)
		}
		if len(p.Pattern) > MaxScrubPatternLen {
			return fmt.Errorf("pattern %q exceeds maximum length of %d characters", p.Name, MaxScrubPatternLen)
		}
		if _, err := regexp.Compile(p.Pattern); err != nil {
			return fmt.Errorf("pattern %q is not a valid regular expression: %v", p.Name, err)
		}
	}
	return nil
}

// builtinPatterns maps a well-known name to its regex. The frontend sends
// {name: "email", builtin: true} and we resolve the pattern here, keeping
// the regex out of user-supplied data.
var builtinPatterns = map[string]string{
	"email": `[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}`,
	"ip":    `\b(?:(?:25[0-5]|2[0-4]\d|[01]?\d\d?)\.){3}(?:25[0-5]|2[0-4]\d|[01]?\d\d?)\b`,
}

type ScrubPattern struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	Builtin bool   `json:"builtin"`
	Enabled bool   `json:"enabled"`
}

type ScrubConfig struct {
	Fields   []string       `json:"fields"`
	Patterns []ScrubPattern `json:"patterns"`
}

var reCache sync.Map // map[string]*regexp.Regexp

func compiledRe(pattern string) (*regexp.Regexp, error) {
	if v, ok := reCache.Load(pattern); ok {
		return v.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	actual, _ := reCache.LoadOrStore(pattern, re)
	return actual.(*regexp.Regexp), nil
}

// ScrubEvent applies PII scrubbing to a raw event JSON payload and returns
// the scrubbed copy. The original slice is not modified.
func ScrubEvent(payload json.RawMessage, cfg ScrubConfig) json.RawMessage {
	fields, regexps := buildScrubber(cfg)
	if len(fields) == 0 && len(regexps) == 0 {
		return payload
	}
	// UseNumber keeps integers above 2^53 (snowflake IDs in tags, extra or
	// span data) exact; decoding into float64 would round them on re-encode.
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return payload
	}
	scrubValue(v, fields, regexps, "")
	out, err := json.Marshal(v)
	if err != nil {
		return payload
	}
	return out
}

// ScrubTransaction applies PII scrubbing to the mutable parts of a transaction:
// name, user fields, span Data blobs, and span Description strings.
// The transaction is modified in place.
func ScrubTransaction(tx *BufferedTransaction, cfg ScrubConfig) {
	fields, regexps := buildScrubber(cfg)
	if _, blocked := fields["transaction"]; blocked {
		tx.Transaction = scrubPlaceholder
	} else {
		tx.Transaction = scrubString(tx.Transaction, regexps)
	}

	if len(fields) > 0 {
		blocked := func(path string) bool {
			_, ok := fields[path]
			return ok
		}
		if blocked("user") {
			tx.UserIdentity, tx.UserID, tx.UserUsername, tx.UserEmail, tx.UserName = "", "", "", "", ""
		} else {
			if blocked("user.id") {
				tx.UserID = ""
			}
			if blocked("user.username") {
				tx.UserUsername = ""
			}
			if blocked("user.email") {
				tx.UserEmail = ""
			}
			if blocked("user.name") {
				tx.UserName = ""
			}
		}
	}
	if len(regexps) > 0 {
		tx.UserID = scrubString(tx.UserID, regexps)
		tx.UserUsername = scrubString(tx.UserUsername, regexps)
		tx.UserEmail = scrubString(tx.UserEmail, regexps)
		tx.UserName = scrubString(tx.UserName, regexps)
	}
	tx.UserIdentity = UserIdentity(tx.UserID, tx.UserUsername, tx.UserEmail)
	if len(fields) == 0 && len(regexps) == 0 {
		return
	}
	for i := range tx.Spans {
		tx.Spans[i].Description = scrubString(tx.Spans[i].Description, regexps)
		if len(tx.Spans[i].Data) > 0 {
			tx.Spans[i].Data = ScrubEvent(tx.Spans[i].Data, cfg)
		}
	}
}

// ScrubLog applies PII scrubbing to a log record: pattern scrubbing on the
// body, and both pattern scrubbing and field-path blocking on attributes.
// Attribute paths are relative to the attributes object, so an attribute named
// "user.email" is blocked by configuring "user.email". This mirrors how span
// Data blobs are scrubbed on transactions. The log is modified in place.
//
// Level, trace and span IDs are left alone, as is the environment and release
// pair lifted out of attributes during parsing: none of them carry free text.
func ScrubLog(l *BufferedLog, cfg ScrubConfig) {
	if len(cfg.Fields) == 0 && len(cfg.Patterns) == 0 {
		return
	}
	fields, regexps := buildScrubber(cfg)
	if len(fields) == 0 && len(regexps) == 0 {
		return
	}
	l.Body = scrubString(l.Body, regexps)
	if len(l.Attributes) > 0 {
		l.Attributes = ScrubEvent(l.Attributes, cfg)
	}
}

// ScrubLogItems applies ScrubLog's rules to a raw log envelope item, for
// forwarding upstream: patterns on each body, and field blocking and patterns
// on attributes, with paths relative to the attributes object. Blocked
// attributes keep their {"value","type"} shape so upstream still accepts them.
func ScrubLogItems(payload json.RawMessage, cfg ScrubConfig) json.RawMessage {
	fields, regexps := buildScrubber(cfg)
	if len(fields) == 0 && len(regexps) == 0 {
		return payload
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return payload
	}
	scrubRecord := func(item any) {
		rec, ok := item.(map[string]any)
		if !ok {
			return
		}
		if body, ok := rec["body"].(string); ok {
			rec["body"] = scrubString(body, regexps)
		}
		attrs, _ := rec["attributes"].(map[string]any)
		for name, attr := range attrs {
			if _, blocked := fields[strings.ToLower(name)]; !blocked {
				attrs[name] = scrubValue(attr, fields, regexps, name)
				continue
			}
			if obj, ok := attr.(map[string]any); ok {
				obj["value"], obj["type"] = scrubPlaceholder, "string"
			} else {
				attrs[name] = scrubPlaceholder
			}
		}
	}
	switch t := v.(type) {
	case map[string]any:
		if items, ok := t["items"].([]any); ok {
			for _, item := range items {
				scrubRecord(item)
			}
		} else {
			scrubRecord(t)
		}
	case []any:
		for _, item := range t {
			scrubRecord(item)
		}
	}
	out, err := json.Marshal(v)
	if err != nil {
		return payload
	}
	return out
}

func buildScrubber(cfg ScrubConfig) (fields map[string]struct{}, regexps []*regexp.Regexp) {
	fields = make(map[string]struct{}, len(cfg.Fields))
	for _, f := range cfg.Fields {
		fields[strings.ToLower(f)] = struct{}{}
	}
	for _, p := range cfg.Patterns {
		if !p.Enabled {
			continue
		}
		pat := p.Pattern
		if p.Builtin {
			bp, ok := builtinPatterns[p.Name]
			if !ok {
				continue
			}
			pat = bp
		}
		if pat == "" {
			continue
		}
		if re, err := compiledRe(pat); err == nil {
			regexps = append(regexps, re)
		}
	}
	return
}

func scrubValue(v any, fields map[string]struct{}, regexps []*regexp.Regexp, path string) any {
	switch val := v.(type) {
	case map[string]any:
		for k, child := range val {
			childPath := k
			if path != "" {
				childPath = path + "." + k
			}
			if _, blocked := fields[strings.ToLower(childPath)]; blocked {
				val[k] = scrubPlaceholder
			} else {
				val[k] = scrubValue(child, fields, regexps, childPath)
			}
		}
		return val
	case []any:
		for i, item := range val {
			val[i] = scrubValue(item, fields, regexps, path)
		}
		return val
	case string:
		return scrubString(val, regexps)
	default:
		return v
	}
}

func scrubString(s string, regexps []*regexp.Regexp) string {
	for _, re := range regexps {
		s = re.ReplaceAllString(s, scrubPlaceholder)
	}
	return s
}

// ScrubProfile applies pattern scrubbing to the free-text metadata on profile
// frames. Absolute paths routinely carry a developer's home directory or a
// deploy path, and function and module names can carry customer identifiers in
// generated code, so all four are run through the configured patterns.
//
// The stacks and samples arrays are pure integers and need nothing. Field-path
// blocking does not apply, matching how the decomposed transaction struct is
// handled. The profile is modified in place.
func ScrubProfile(p *Profile, cfg ScrubConfig) {
	_, regexps := buildScrubber(cfg)
	if len(regexps) == 0 {
		return
	}
	for i := range p.Frames {
		f := &p.Frames[i]
		f.AbsPath = scrubString(f.AbsPath, regexps)
		f.Filename = scrubString(f.Filename, regexps)
		f.Function = scrubString(f.Function, regexps)
		f.Module = scrubString(f.Module, regexps)
		// Package is the dynamic library path on native platforms and the
		// container on Java, so it carries the same deploy paths as AbsPath.
		f.Package = scrubString(f.Package, regexps)
	}
}
