package db

import (
	"context"
	"testing"

	"9router/proxy/internal/models"
)

// A variant is one prompt attached to one name backed by exactly one
// provider/model, and it resolves through a generated single-member combo of
// the same name. Every lifecycle write keeps both stores in sync: the combo
// row carries the backing model, the variant record carries the prompt.
func TestVariantLifecycleKeepsComboInSync(t *testing.T) {
	repo := newSettingsRepo(t)
	ctx := context.Background()

	if err := repo.CreateVariant(ctx, "gpt4o-artful", "openai/gpt-4o", "VARIANT PROMPT"); err != nil {
		t.Fatalf("CreateVariant: %v", err)
	}
	v, err := repo.GetVariant(ctx, "gpt4o-artful")
	if err != nil {
		t.Fatalf("GetVariant: %v", err)
	}
	if v == nil || v.Prompt != "VARIANT PROMPT" {
		t.Fatalf("variant record missing after create: %+v", v)
	}
	combo, err := repo.GetComboByName("gpt4o-artful")
	if err != nil {
		t.Fatalf("GetComboByName: %v", err)
	}
	if combo == nil || combo.Kind == nil || *combo.Kind != "variant" {
		t.Fatalf("variant did not generate its combo: %+v", combo)
	}
	names, err := ParseComboModelNames(combo.Models)
	if err != nil {
		t.Fatalf("ParseComboModelNames: %v", err)
	}
	if len(names) != 1 || names[0] != "openai/gpt-4o" {
		t.Fatalf("generated combo members = %v, want [openai/gpt-4o]", names)
	}

	// Rename moves the bare name the combo answers to and the variant record
	// together, or the request path loses the prompt.
	if err := repo.UpdateVariant(ctx, "gpt4o-artful", "gpt4o-vivid", "", ""); err != nil {
		t.Fatalf("UpdateVariant rename: %v", err)
	}
	if v, _ := repo.GetVariant(ctx, "gpt4o-artful"); v != nil {
		t.Fatalf("old variant name survived rename: %+v", v)
	}
	if v, _ := repo.GetVariant(ctx, "gpt4o-vivid"); v == nil {
		t.Fatal("renamed variant record missing")
	}
	if combo, _ := repo.GetComboByName("gpt4o-vivid"); combo == nil {
		t.Fatal("renamed combo missing")
	}
	if combo, _ := repo.GetComboByName("gpt4o-artful"); combo != nil {
		t.Fatal("old combo name survived rename")
	}

	// Re-backing rewrites the single member of the generated combo.
	if err := repo.UpdateVariant(ctx, "gpt4o-vivid", "", "openai/gpt-4o-mini", ""); err != nil {
		t.Fatalf("UpdateVariant rebind: %v", err)
	}
	names, err = ParseComboModelNames(mustVariantCombo(t, repo, "gpt4o-vivid").Models)
	if err != nil {
		t.Fatalf("ParseComboModelNames after rebind: %v", err)
	}
	if len(names) != 1 || names[0] != "openai/gpt-4o-mini" {
		t.Fatalf("rebound members = %v, want [openai/gpt-4o-mini]", names)
	}

	// Editing the prompt keeps the combo untouched.
	if err := repo.UpdateVariant(ctx, "gpt4o-vivid", "", "", "SECOND PROMPT"); err != nil {
		t.Fatalf("UpdateVariant prompt: %v", err)
	}
	if v, _ := repo.GetVariant(ctx, "gpt4o-vivid"); v == nil || v.Prompt != "SECOND PROMPT" {
		t.Fatalf("prompt edit lost: %+v", v)
	}

	if err := repo.DeleteVariant(ctx, "gpt4o-vivid"); err != nil {
		t.Fatalf("DeleteVariant: %v", err)
	}
	if v, _ := repo.GetVariant(ctx, "gpt4o-vivid"); v != nil {
		t.Fatalf("variant record survived delete: %+v", v)
	}
	if combo, _ := repo.GetComboByName("gpt4o-vivid"); combo != nil {
		t.Fatalf("generated combo survived variant delete: %+v", combo)
	}
}

// The generic combo writers are the other way an operator can reach a
// variant's combo row; a rename or delete there must not orphan the record.
func TestComboWritersKeepVariantRecordSynced(t *testing.T) {
	repo := newSettingsRepo(t)
	ctx := context.Background()

	if err := repo.CreateVariant(ctx, "gpt4o-artful", "openai/gpt-4o", "VARIANT PROMPT"); err != nil {
		t.Fatalf("CreateVariant: %v", err)
	}
	combo := mustVariantCombo(t, repo, "gpt4o-artful")
	if err := repo.UpdateCombo(combo.ID, "gpt4o-vivid", "variant", combo.Models, "", ""); err != nil {
		t.Fatalf("UpdateCombo rename: %v", err)
	}
	if v, _ := repo.GetVariant(ctx, "gpt4o-artful"); v != nil {
		t.Fatalf("variant record kept the old name: %+v", v)
	}
	if v, _ := repo.GetVariant(ctx, "gpt4o-vivid"); v == nil {
		t.Fatal("variant record did not follow the combo rename")
	}
	if err := repo.DeleteCombo(combo.ID); err != nil {
		t.Fatalf("DeleteCombo: %v", err)
	}
	if v, _ := repo.GetVariant(ctx, "gpt4o-vivid"); v != nil {
		t.Fatalf("combo delete orphaned the variant record: %+v", v)
	}
}

// The documented injection order is global -> key -> combo -> variant ->
// model+key. On the resolver that reads: the global exclude list denies a
// variant, and a variant outranks the backing model's own binding.
func TestVariantResolverTierOrder(t *testing.T) {
	repo := newSettingsRepo(t)
	ctx := context.Background()

	if err := repo.SaveJailbreakPreset(&JailbreakDoc{ID: "backpreset", Name: "Back", Prompt: "BACKING MODEL BINDING"}); err != nil {
		t.Fatalf("SaveJailbreakPreset: %v", err)
	}
	if err := repo.SetJailbreakModelPreset("openai/gpt-4o", "backpreset", true); err != nil {
		t.Fatalf("SetJailbreakModelPreset: %v", err)
	}
	if err := repo.CreateVariant(ctx, "gpt4o-artful", "openai/gpt-4o", "VARIANT PROMPT"); err != nil {
		t.Fatalf("CreateVariant: %v", err)
	}

	doc, err := repo.ResolveJailbreakDoc("", "gpt4o-artful", "openai/gpt-4o", "gpt-4o")
	if err != nil {
		t.Fatalf("ResolveJailbreakDoc variant: %v", err)
	}
	if doc == nil || doc.Prompt != "VARIANT PROMPT" {
		t.Fatalf("variant request must resolve to the variant prompt, got %+v", doc)
	}

	// The raw model id keeps its own injection and never sees the variant's.
	doc, err = repo.ResolveJailbreakDoc("", "openai/gpt-4o", "gpt-4o")
	if err != nil {
		t.Fatalf("ResolveJailbreakDoc raw: %v", err)
	}
	if doc == nil || doc.Prompt != "BACKING MODEL BINDING" {
		t.Fatalf("raw model request lost its own binding, got %+v", doc)
	}

	// A variant used inside another combo is a leg, not the client id: only
	// the direct call injects.
	doc, err = repo.ResolveJailbreakDoc("", "outer-combo", "openai/gpt-4o", "gpt-4o")
	if err != nil {
		t.Fatalf("ResolveJailbreakDoc nested: %v", err)
	}
	if doc == nil || doc.Prompt != "BACKING MODEL BINDING" {
		t.Fatalf("nested variant must not inject its prompt, got %+v", doc)
	}

	// Renaming keeps the new name injectable and the old name inert.
	if err := repo.UpdateVariant(ctx, "gpt4o-artful", "gpt4o-vivid", "", ""); err != nil {
		t.Fatalf("UpdateVariant rename: %v", err)
	}
	doc, err = repo.ResolveJailbreakDoc("", "gpt4o-vivid", "openai/gpt-4o", "gpt-4o")
	if err != nil || doc == nil || doc.Prompt != "VARIANT PROMPT" {
		t.Fatalf("renamed variant must still inject, got %+v (%v)", doc, err)
	}
	doc, err = repo.ResolveJailbreakDoc("", "gpt4o-artful", "openai/gpt-4o", "gpt-4o")
	if err != nil || doc == nil || doc.Prompt != "BACKING MODEL BINDING" {
		t.Fatalf("pre-rename name must fall back to the backing binding, got %+v (%v)", doc, err)
	}

	// The global exclude list outranks every tier, a variant included.
	if err := repo.SaveJailbreakExcludes([]JailbreakKeyword{{Text: "gpt4o-vivid"}}); err != nil {
		t.Fatalf("SaveJailbreakExcludes: %v", err)
	}
	doc, err = repo.ResolveJailbreakDoc("", "gpt4o-vivid", "openai/gpt-4o", "gpt-4o")
	if err != nil {
		t.Fatalf("ResolveJailbreakDoc excluded: %v", err)
	}
	if doc != nil {
		t.Fatalf("global exclude must deny a variant, got %+v", doc)
	}
}

// The explain path resolves the same way the request path does; a variant that
// injects must not read as a no-match on the dashboard's test-match field.
func TestExplainJailbreakReportsVariantTier(t *testing.T) {
	repo := newSettingsRepo(t)
	if err := repo.CreateVariant(context.Background(), "gpt4o-artful", "openai/gpt-4o", "VARIANT PROMPT"); err != nil {
		t.Fatalf("CreateVariant: %v", err)
	}
	m, err := repo.ExplainJailbreakDoc("", "gpt4o-artful", "openai/gpt-4o", "gpt-4o")
	if err != nil {
		t.Fatalf("ExplainJailbreakDoc: %v", err)
	}
	if m == nil || !m.Injected || m.Reason != "variant" {
		t.Fatalf("explain must report the variant tier, got %+v", m)
	}
	m, err = repo.ExplainJailbreakDoc("", "openai/gpt-4o", "gpt-4o")
	if err != nil {
		t.Fatalf("ExplainJailbreakDoc raw: %v", err)
	}
	if m != nil && m.Injected {
		t.Fatalf("raw model must not report a variant injection, got %+v", m)
	}
}

func TestVariantValidation(t *testing.T) {
	repo := newSettingsRepo(t)
	ctx := context.Background()

	if err := repo.CreateVariant(ctx, "", "openai/gpt-4o", "P"); err == nil {
		t.Fatal("empty variant name must be refused")
	}
	if err := repo.CreateVariant(ctx, "v1", "gpt-4o", "P"); err == nil {
		t.Fatal("backing without a provider segment must be refused")
	}
	if err := repo.CreateVariant(ctx, "v1", "openai/", "P"); err == nil {
		t.Fatal("empty backing model must be refused")
	}
	if err := repo.CreateVariant(ctx, "v1", "openai/gpt-4o", ""); err == nil {
		t.Fatal("empty prompt must be refused")
	}
	if err := repo.CreateVariant(ctx, "v1", "openai/gpt-4o", "P"); err != nil {
		t.Fatalf("CreateVariant: %v", err)
	}
	if err := repo.CreateVariant(ctx, "v1", "openai/gpt-4o-mini", "P2"); err == nil {
		t.Fatal("duplicate variant name must be refused")
	}
	// The backing must be a real model id, not another combo: a combo backing
	// would make the variant a second-order expansion nobody can predict.
	if err := repo.CreateCombo("combo-x", "combo-x", "", `["openai/gpt-4o"]`, "fallback", ""); err != nil {
		t.Fatalf("CreateCombo: %v", err)
	}
	if err := repo.CreateVariant(ctx, "v2", "combo-x", "P"); err == nil {
		t.Fatal("combo-named backing must be refused")
	}
}

func mustVariantCombo(t *testing.T, repo *Repo, name string) *models.Combo {
	t.Helper()
	combo, err := repo.GetComboByName(name)
	if err != nil {
		t.Fatalf("GetComboByName(%s): %v", name, err)
	}
	if combo == nil {
		t.Fatalf("combo %s not found", name)
	}
	return combo
}
