package sandbox

import (
	"strings"
	"testing"
)

func TestBuildCloneFromTemplateSQL(t *testing.T) {
	stmts, err := BuildCloneFromTemplateSQL("checkout_db", "checkout_tmpl")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stmts) != 3 || !strings.Contains(stmts[2], `TEMPLATE "checkout_tmpl"`) {
		t.Fatalf("unexpected statements: %#v", stmts)
	}
	if _, err := BuildCloneFromTemplateSQL("checkout_db; DROP TABLE x", "checkout_tmpl"); err == nil {
		t.Fatal("expected SQL injection identifier rejection")
	}
	if _, err := BuildCloneFromTemplateSQL("same_db", "same_db"); err == nil {
		t.Fatal("expected identical target/template rejection")
	}
}

func TestBuildHardenedHostConfig(t *testing.T) {
	hc := BuildHardenedHostConfig(1.0, 512<<20, 128, true, nil)
	if hc.Privileged {
		t.Fatal("target container must never be privileged")
	}
	if len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" {
		t.Fatalf("expected CapDrop [ALL], got %#v", hc.CapDrop)
	}
	if len(hc.SecurityOpt) != 1 || hc.SecurityOpt[0] != "no-new-privileges:true" {
		t.Fatalf("expected no-new-privileges, got %#v", hc.SecurityOpt)
	}
	if hc.Resources.PidsLimit == nil || *hc.Resources.PidsLimit != 128 {
		t.Fatalf("expected PidsLimit 128, got %v", hc.Resources.PidsLimit)
	}
	if len(hc.Binds) != 0 || len(hc.Mounts) != 0 {
		t.Fatal("target container must never receive host binds or mounts")
	}
	if hc.Resources.MemorySwap != 512<<20 {
		t.Fatalf("expected MemorySwap locked to Memory (%d), got %d", 512<<20, hc.Resources.MemorySwap)
	}
	hcZero := BuildHardenedHostConfig(1e-12, 512<<20, 128, true, nil)
	if hcZero.Resources.NanoCPUs <= 0 {
		t.Fatalf("expected NanoCPUs clamped > 0, got %d", hcZero.Resources.NanoCPUs)
	}
}

func TestResourceLabels(t *testing.T) {
	labels := ResourceLabels("run-abc", "app")
	if labels[LabelManaged] != "true" || labels[LabelRunID] != "run-abc" || labels[LabelRole] != "app" {
		t.Fatalf("unexpected labels: %#v", labels)
	}
}
