package acp

import (
	"reflect"
	"testing"
)

func TestModelCatalogRebuildRoutingIndexRealAgyCatalog(t *testing.T) {
	res := &SessionNewResult{
		SessionID: "sess-real-shape",
		Models: ModelsState{
			CurrentModelID: "gemini-4-neon-high",
			AvailableModels: []ModelInfo{
				{ModelID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)"},
				{ModelID: "gemini-4-neon-xhigh", Name: "Gemini 4 Neon (XHigh)"},
				{ModelID: "gemini-4-neon-medium", Name: "Gemini 4 Neon (Medium)"},
				{ModelID: "gemini-4-neon-low", Name: "Gemini 4 Neon (Low)"},
				{ModelID: "gemini-4-carbon-medium", Name: "Gemini 4 Carbon (Medium)"},
				{ModelID: "gemini-4-carbon-high", Name: "Gemini 4 Carbon (High)"},
				{ModelID: "gemini-4-carbon-low", Name: "Gemini 4 Carbon (Low)"},
				{ModelID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)"},
				{ModelID: "gemini-4-hydrogen-xhigh", Name: "Gemini 4 Hydrogen (XHigh)"},
				{ModelID: "gemini-4-hydrogen-medium", Name: "Gemini 4 Hydrogen (Medium)"},
				{ModelID: "gemini-4-hydrogen-low", Name: "Gemini 4 Hydrogen (Low)"},
				{ModelID: "gemini-pro-orchestrator-neon", Name: "Orchestrator (Neon)"},
				{ModelID: "gemini-pro-orchestrator", Name: "Orchestrator (Carbon)"},
				{ModelID: "gemini-pro-orchestrator-argon", Name: "Orchestrator (Argon)"},
				{ModelID: "claude-opus-5-5-low", Name: "Claude Opus 5.5 (Low)"},
				{ModelID: "claude-opus-5-5-medium", Name: "Claude Opus 5.5 (Medium)"},
				{ModelID: "claude-opus-5-5-high", Name: "Claude Opus 5.5 (High)"},
				{ModelID: "claude-sonnet-5-5-low", Name: "Claude Sonnet 5.5 (Low)"},
				{ModelID: "claude-sonnet-5-5-medium", Name: "Claude Sonnet 5.5 (Medium)"},
				{ModelID: "claude-sonnet-5-5-high", Name: "Claude Sonnet 5.5 (High)"},
			},
		},
		ConfigOptions: []ConfigOption{
			{
				ID:           "model",
				CurrentValue: "gemini-4-neon",
				Options: []ConfigOptionEntry{
					{Value: "gemini-4-neon", Name: "Gemini 4 Neon"},
					{Value: "gemini-4-carbon", Name: "Gemini 4 Carbon"},
					{Value: "gemini-4-hydrogen", Name: "Gemini 4 Hydrogen"},
					{Value: "gemini-pro-orchestrator-neon", Name: "Orchestrator (Neon)"},
					{Value: "gemini-pro-orchestrator", Name: "Orchestrator (Carbon)"},
					{Value: "gemini-pro-orchestrator-argon", Name: "Orchestrator (Argon)"},
					{Value: "claude-opus-5-5", Name: "Claude Opus 5.5"},
					{Value: "claude-sonnet-5-5", Name: "Claude Sonnet 5.5"},
				},
			},
			{
				ID:           "thought_level",
				CurrentValue: "high",
				Options: []ConfigOptionEntry{
					{Value: "low", Name: "Low"},
					{Value: "medium", Name: "Medium"},
					{Value: "high", Name: "High"},
					{Value: "xhigh", Name: "Extra"},
				},
			},
		},
	}

	var cat ModelCatalog
	cat.UpdateFromSession(res)

	if cat.DefaultBaseModelID != "gemini-4-neon" {
		t.Fatalf("expected DefaultBaseModelID=gemini-4-neon, got %q", cat.DefaultBaseModelID)
	}

	expectedExposed := []string{
		"gemini-4-neon",
		"gemini-4-carbon",
		"gemini-4-hydrogen",
		"gemini-pro-orchestrator-neon",
		"gemini-pro-orchestrator",
		"gemini-pro-orchestrator-argon",
		"claude-opus-5-5",
		"claude-sonnet-5-5",
	}
	var gotExposed []string
	for _, sp := range cat.ExposedModels {
		gotExposed = append(gotExposed, sp.ID)
	}
	if !reflect.DeepEqual(gotExposed, expectedExposed) {
		t.Fatalf("exposed models mismatch:\ngot:  %v\nwant: %v", gotExposed, expectedExposed)
	}

	// Verify thinking levels per model.
	if want := []string{"low", "medium", "high", "xhigh"}; !reflect.DeepEqual(cat.BaseSpecs["gemini-4-neon"].SupportedLevels, want) {
		t.Fatalf("gemini-4-neon levels got %v, want %v", cat.BaseSpecs["gemini-4-neon"].SupportedLevels, want)
	}
	if want := []string{"low", "medium", "high"}; !reflect.DeepEqual(cat.BaseSpecs["gemini-4-carbon"].SupportedLevels, want) {
		t.Fatalf("gemini-4-carbon levels got %v, want %v", cat.BaseSpecs["gemini-4-carbon"].SupportedLevels, want)
	}
	if want := []string{"low", "medium", "high"}; !reflect.DeepEqual(cat.BaseSpecs["claude-opus-5-5"].SupportedLevels, want) {
		t.Fatalf("claude-opus-5-5 levels got %v, want %v", cat.BaseSpecs["claude-opus-5-5"].SupportedLevels, want)
	}

	// Orchestrator models must NOT misclassify sibling `-neon`/`-argon` base models as variants!
	for _, orch := range []string{"gemini-pro-orchestrator", "gemini-pro-orchestrator-neon", "gemini-pro-orchestrator-argon"} {
		sp := cat.BaseSpecs[orch]
		if len(sp.Variants) != 0 || sp.DirectModelID != orch {
			t.Fatalf("orchestrator %s should be direct non-thinking model, got %+v", orch, sp)
		}
		if _, isVar := cat.VariantToBase[orch]; isVar {
			t.Fatalf("orchestrator %s must not appear in VariantToBase", orch)
		}
	}

	// Verify reverse variant lookup.
	if ref, ok := cat.VariantToBase["gemini-4-neon-xhigh"]; !ok || ref.BaseModel != "gemini-4-neon" || ref.Level != "xhigh" {
		t.Fatalf("unexpected VariantToBase for gemini-4-neon-xhigh: %+v ok=%v", ref, ok)
	}
	if ref, ok := cat.VariantToBase["claude-sonnet-5-5-medium"]; !ok || ref.BaseModel != "claude-sonnet-5-5" || ref.Level != "medium" {
		t.Fatalf("unexpected VariantToBase for claude-sonnet-5-5-medium: %+v ok=%v", ref, ok)
	}
}
