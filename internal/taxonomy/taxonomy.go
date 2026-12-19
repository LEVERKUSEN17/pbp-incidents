// Package taxonomy loads taxonomy.json and validates precise event classification.
package taxonomy

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

type TypeInfo struct {
	Code            string `json:"code"`
	CategoryCode    string `json:"category_code"`
	SubcategoryCode string `json:"subcategory_code"`
	Label           string `json:"label"`
	Description     string `json:"description"`
	DefaultSeverity string `json:"default_severity"`
	BreakingDefault bool   `json:"breaking_default"`
	PBPRecorded     bool   `json:"pbp_recorded"`
}

type CategoryInfo struct {
	Code          string   `json:"code"`
	Label         string   `json:"label"`
	Description   string   `json:"description"`
	Subcategories []string `json:"subcategories"`
}

type rawType struct {
	Code            string `json:"code"`
	Label           string `json:"label"`
	Description     string `json:"description"`
	DefaultSeverity string `json:"default_severity"`
	BreakingDefault bool   `json:"breaking_default"`
	PBPRecorded     bool   `json:"pbp_recorded"`
}

type rawSubcategory struct {
	Code  string    `json:"code"`
	Label string    `json:"label"`
	Types []rawType `json:"types"`
}

type rawCategory struct {
	Code          string           `json:"code"`
	Label         string           `json:"label"`
	Description   string           `json:"description"`
	Subcategories []rawSubcategory `json:"subcategories"`
}

type rawTaxonomy struct {
	Version            string            `json:"version"`
	SeverityLevels     []string          `json:"severity_levels"`
	VerificationLevels []string          `json:"verification_levels"`
	ConfidenceLevels   []string          `json:"confidence_levels"`
	StatusLevels       []string          `json:"status_levels"`
	SourceTypes        []string          `json:"source_types"`
	LegacyAliases      map[string]string `json:"legacy_aliases"`
	Categories         []rawCategory     `json:"categories"`
}

type Taxonomy struct {
	Version            string
	SeverityLevels     []string
	VerificationLevels []string
	ConfidenceLevels   []string
	StatusLevels       []string
	SourceTypes        []string
	LegacyAliases      map[string]string
	Categories         map[string]CategoryInfo
	CategoryOrder      []string
	Types              map[string]TypeInfo
	TypeOrder          []string
	SubcategoryLabels  map[string]string
	typeLookup         map[string]string
}

func Load(data []byte) (*Taxonomy, error) {
	var raw rawTaxonomy
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse taxonomy: %w", err)
	}
	t := &Taxonomy{
		Version:            raw.Version,
		SeverityLevels:     raw.SeverityLevels,
		VerificationLevels: raw.VerificationLevels,
		ConfidenceLevels:   raw.ConfidenceLevels,
		StatusLevels:       raw.StatusLevels,
		SourceTypes:        raw.SourceTypes,
		LegacyAliases:      raw.LegacyAliases,
		Categories:         map[string]CategoryInfo{},
		Types:              map[string]TypeInfo{},
		SubcategoryLabels:  map[string]string{},
		typeLookup:         map[string]string{},
	}
	if t.LegacyAliases == nil {
		t.LegacyAliases = map[string]string{}
	}
	if len(t.SeverityLevels) == 0 {
		t.SeverityLevels = []string{"info", "low", "medium", "high", "critical"}
	}
	if len(t.VerificationLevels) == 0 {
		t.VerificationLevels = []string{"unverified", "corroborated", "official", "rejected"}
	}
	if len(t.ConfidenceLevels) == 0 {
		t.ConfidenceLevels = []string{"low", "medium", "high"}
	}
	if len(t.StatusLevels) == 0 {
		t.StatusLevels = []string{"open", "monitoring", "resolved", "dismissed"}
	}
	if len(t.SourceTypes) == 0 {
		t.SourceTypes = []string{"manual", "other"}
	}

	for _, cat := range raw.Categories {
		info := CategoryInfo{Code: cat.Code, Label: cat.Label, Description: cat.Description}
		for _, sub := range cat.Subcategories {
			info.Subcategories = append(info.Subcategories, sub.Code)
			t.SubcategoryLabels[cat.Code+"."+sub.Code] = sub.Label
			for _, rt := range sub.Types {
				if _, exists := t.Types[rt.Code]; exists {
					return nil, fmt.Errorf("duplicate type code %s", rt.Code)
				}
				defSev := rt.DefaultSeverity
				if defSev == "" {
					defSev = "medium"
				}
				ti := TypeInfo{
					Code: rt.Code, CategoryCode: cat.Code, SubcategoryCode: sub.Code,
					Label: rt.Label, Description: rt.Description, DefaultSeverity: defSev,
					BreakingDefault: rt.BreakingDefault, PBPRecorded: rt.PBPRecorded,
				}
				t.Types[rt.Code] = ti
				t.TypeOrder = append(t.TypeOrder, rt.Code)
				t.typeLookup[strings.ToLower(rt.Code)] = rt.Code
			}
		}
		t.Categories[cat.Code] = info
		t.CategoryOrder = append(t.CategoryOrder, cat.Code)
	}
	return t, nil
}

func (t *Taxonomy) ResolveType(value string) (string, bool) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return "", false
	}
	if _, ok := t.Types[raw]; ok {
		return raw, true
	}
	if canonical, ok := t.LegacyAliases[raw]; ok {
		if _, exists := t.Types[canonical]; exists {
			return canonical, true
		}
	}
	if canonical, ok := t.typeLookup[strings.ToLower(raw)]; ok {
		return canonical, true
	}
	for alias, canonical := range t.LegacyAliases {
		if strings.EqualFold(alias, raw) {
			if _, exists := t.Types[canonical]; exists {
				return canonical, true
			}
		}
	}
	return "", false
}

func (t *Taxonomy) TypeInfo(codeOrAlias string) (TypeInfo, bool) {
	canonical, ok := t.ResolveType(codeOrAlias)
	if !ok {
		return TypeInfo{}, false
	}
	ti, ok := t.Types[canonical]
	return ti, ok
}

func (t *Taxonomy) ValidateEnum(name, value string, allowed []string, def string) (string, error) {
	if strings.TrimSpace(value) == "" {
		if def != "" {
			return def, nil
		}
		return "", nil
	}
	norm := strings.ToLower(strings.TrimSpace(value))
	for _, a := range allowed {
		if norm == a {
			return norm, nil
		}
	}
	return "", fmt.Errorf("invalid %s %q; allowed: %s", name, value, strings.Join(allowed, ", "))
}

func (t *Taxonomy) ValidateSeverity(value, def string) (string, error) {
	if def == "" {
		def = "medium"
	}
	return t.ValidateEnum("severity", value, t.SeverityLevels, def)
}

func (t *Taxonomy) ValidateVerification(value string) (string, error) {
	return t.ValidateEnum("verification_status", value, t.VerificationLevels, "unverified")
}

func (t *Taxonomy) ValidateConfidence(value string) (string, error) {
	return t.ValidateEnum("confidence", value, t.ConfidenceLevels, "")
}

func (t *Taxonomy) ValidateStatus(value string) (string, error) {
	return t.ValidateEnum("event_status", value, t.StatusLevels, "open")
}

func (t *Taxonomy) ValidateSourceType(value string) (string, error) {
	return t.ValidateEnum("source_type", value, t.SourceTypes, "manual")
}

func (t *Taxonomy) ValidateClassification(value any) (TypeInfo, error) {
	switch v := value.(type) {
	case string:
		ti, ok := t.TypeInfo(v)
		if !ok {
			return TypeInfo{}, fmt.Errorf("unknown event type: %s", v)
		}
		return ti, nil
	case map[string]any:
		typeRaw := firstString(v, "type", "code", "incident_type")
		if typeRaw == "" {
			return TypeInfo{}, fmt.Errorf("classification.type is required")
		}
		canonical, ok := t.ResolveType(typeRaw)
		if !ok {
			return TypeInfo{}, fmt.Errorf("unknown classification.type: %s", typeRaw)
		}
		ti := t.Types[canonical]
		if cat := firstString(v, "category", "category_code"); cat != "" && cat != ti.CategoryCode {
			return TypeInfo{}, fmt.Errorf("classification.category %q does not match type %s (expected %q)", cat, ti.Code, ti.CategoryCode)
		}
		if sub := firstString(v, "subcategory", "subcategory_code"); sub != "" && sub != ti.SubcategoryCode {
			return TypeInfo{}, fmt.Errorf("classification.subcategory %q does not match type %s (expected %q)", sub, ti.Code, ti.SubcategoryCode)
		}
		if pbp, ok := v["pbp_recorded"].(bool); ok && pbp {
			return TypeInfo{}, fmt.Errorf("only PBP-unrecorded events are supported (classification.pbp_recorded must be false)")
		}
		if ti.PBPRecorded {
			return TypeInfo{}, fmt.Errorf("only PBP-unrecorded events are supported")
		}
		return ti, nil
	default:
		return TypeInfo{}, fmt.Errorf("classification must be an object or type code string")
	}
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// SortedTypeCodes returns canonical type codes sorted alphabetically.
func (t *Taxonomy) SortedTypeCodes() []string {
	out := append([]string(nil), t.TypeOrder...)
	sort.Strings(out)
	return out
}
