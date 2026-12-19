package taxonomy

import (
	"testing"

	pbpincidents "github.com/LEVERKUSEN17/pbp-incidents"
)

func TestTaxonomyValidation(t *testing.T) {
	tax, err := Load(pbpincidents.TaxonomyJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(tax.CategoryOrder) != 9 {
		t.Fatalf("expected 9 categories, got %d", len(tax.CategoryOrder))
	}
	if len(tax.Types) != 48 {
		t.Fatalf("expected 48 types, got %d", len(tax.Types))
	}
	if canonical, ok := tax.ResolveType("player_protest"); !ok || canonical != "player_conduct.player_protest" {
		t.Fatalf("legacy alias resolution failed: %q %v", canonical, ok)
	}
	info, err := tax.ValidateClassification(map[string]any{
		"category":     "player_conduct",
		"subcategory":  "protest",
		"type":         "player_conduct.player_protest",
		"pbp_recorded": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.CategoryCode != "player_conduct" {
		t.Fatalf("unexpected category: %s", info.CategoryCode)
	}
	if _, err := tax.ValidateClassification(map[string]any{
		"category": "officiating", "subcategory": "protest",
		"type": "player_conduct.player_protest", "pbp_recorded": false,
	}); err == nil {
		t.Fatal("expected mismatch error")
	}
	if _, err := tax.ValidateClassification(map[string]any{
		"type": "player_conduct.player_protest", "pbp_recorded": true,
	}); err == nil {
		t.Fatal("expected pbp_recorded rejection")
	}
}
