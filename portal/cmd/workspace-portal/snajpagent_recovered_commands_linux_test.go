package main

import (
	"context"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestSnajpagentRecoveredCommandRoles(t *testing.T) {
	selection := &portalServingSelection{
		packageRoot: "/b", declaredPrimary: "/r", previousPrimary: "/d", savedPrimary: "/h",
		savedN: "/n", recoveryPackage: "/recovery",
	}
	for _, row := range []struct {
		name           string
		source, target string
		accepted       bool
	}{
		{"A original", "/a", "/recovery", true},
		{"H original", "/h", "/recovery", true},
		{"D original", "/d", "/recovery", true},
		{"unselected original", "/viewer", "/recovery", false},
		{"old owner", "/h", "/h", false},
		{"crossed primary", "/h", "/r", false},
		{"crossed recovery", "/h", "/other-recovery", false},
		{"missing original", "", "/recovery", false},
		{"same root", "/recovery", "/recovery", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := selection.checkRecoveryPackageRoles("/a", row.source, row.target) == nil
			if got != row.accepted {
				t.Fatalf("recovered pair accepted = %t", got)
			}
		})
	}
	if err := (&portalServingSelection{packageRoot: "/b"}).checkRecoveryPackageRoles("/a", "/a", "/recovery"); err == nil {
		t.Fatal("an old viewer without an explicit recovery role selected a successor")
	}
}

func TestSnajpagentRecoveredDurableSendChecksOnlyTheSelectedPair(t *testing.T) {
	checks := 0
	pair := snajpagentCommandRecovery{selection: &portalServingSelection{
		recoveryPackage: "/recovery", recoveryReader: "/passive/bin/snajpagent",
		check: func() error {
			checks++
			return errPortalServingSelection
		},
	}}
	for _, crossed := range [][2]string{
		{"/ordinary", "/passive/bin/snajpagent"}, {"/recovery", "/own/bin/snajpagent"},
		{"", "/passive/bin/snajpagent"}, {"/recovery", ""},
	} {
		if pair.checkDurableSend(t.Context(), crossed[0], crossed[1]) == nil || checks != 0 {
			t.Fatal("an unselected pair reached the installed authority check")
		}
	}
	if pair.checkDurableSend(t.Context(), "/recovery", "/passive/bin/snajpagent") == nil || checks != 1 {
		t.Fatal("the selected pair bypassed the withdrawn installed authority")
	}
}

func TestSnajpagentRecoveredCommandRejectsBeforeFinish(t *testing.T) {
	scope := portalweb.SnajpagentReceiptScope{Workspace: "/fixture/workspace", WorkspaceName: "fixture", UserStateRoot: "/fixture/state"}
	pair := snajpagentCommandRecovery{
		selection: &portalServingSelection{recoveryPackage: "/recovery", check: func() error { return nil }},
		options:   serveOptions{workspace: scope.Workspace, workspaceName: scope.WorkspaceName, userStateRoot: scope.UserStateRoot, packageRoot: "/a"},
	}
	makeArm := func(app string) sessionlaunch.ManagedResumeRecord {
		var arm sessionlaunch.ManagedResumeRecord
		arm.Request.Spec.Descriptor.AppStorePath = app
		return arm
	}
	source := sessionlaunch.ManagedRecoveryResumeSource{SourceApp: "/a", TargetApp: "/recovery"}
	finish := func(context.Context, portalweb.SnajpagentReceiptScope, string,
		sessionlaunch.ManagedRecoveryResumeSource, sessionlaunch.ManagedResumeRecord,
	) error {
		t.Fatal("incomplete command evidence reached the handback verifier")
		return nil
	}
	check := func(ctx context.Context) error { return ctx.Err() }
	crossed := scope
	crossed.UserStateRoot = "/other/state"
	if err := pair.verify(check, finish)(t.Context(), crossed, "", source, makeArm("/recovery")); err == nil {
		t.Fatal("accepted crossed authority")
	}
	if err := pair.verify(check, finish)(t.Context(), scope, "", source, makeArm("/a")); err == nil {
		t.Fatal("accepted old app as current arm")
	}
	if err := pair.verify(check, nil)(t.Context(), scope, "", source, makeArm("/recovery")); err == nil {
		t.Fatal("accepted a missing terminal verifier")
	}
	lost := func(context.Context) error { return errPortalServingSelection }
	if err := pair.verify(lost, finish)(t.Context(), scope, "", source, makeArm("/recovery")); err == nil {
		t.Fatal("accepted revoked ordinary authority")
	}
}
