// Copyright 2026 Benjamin Touchard (Kolapsis)
// SPDX-License-Identifier: Apache-2.0

package notes

import (
	"testing"

	"github.com/kolapsis/palier/internal/version"
)

func mustParse(t *testing.T, tag string) version.V {
	t.Helper()
	v, ok := version.Parse(tag)
	if !ok {
		t.Fatalf("Parse(%q) failed", tag)
	}
	return v
}

func TestAffectsChannelFiltering(t *testing.T) {
	// The bug from issue #21: a stable tag reported as vulnerable because of a beta range.
	// Advisory with separate stable and beta ranges, as FileBrowser Quantum publishes.
	advisory := Advisory{
		ID:       "GHSA-35fc-33cp-74g2",
		Affected: []string{"<= 2.1.0-stable", "<= 2.2.0-beta"},
		Patched:  []string{"2.1.1-stable", "2.2.1-beta"},
	}

	// 2.1.1-stable has the fix: the stable range does not match, the beta range must be skipped.
	stable := mustParse(t, "2.1.1-stable")
	if advisory.Affects(stable) {
		t.Error("2.1.1-stable should not be affected: the stable fix is applied and the beta range must be skipped")
	}

	// 2.1.0-stable is vulnerable: the stable range matches and the fix is above.
	vulnerable := mustParse(t, "2.1.0-stable")
	if !advisory.Affects(vulnerable) {
		t.Error("2.1.0-stable should be affected: the stable range matches and 2.1.1-stable is above")
	}

	// 2.2.0-beta is vulnerable on the beta channel.
	beta := mustParse(t, "2.2.0-beta")
	if !advisory.Affects(beta) {
		t.Error("2.2.0-beta should be affected: the beta range matches and 2.2.1-beta is above")
	}

	// 2.2.1-beta has the beta fix.
	betaFixed := mustParse(t, "2.2.1-beta")
	if advisory.Affects(betaFixed) {
		t.Error("2.2.1-beta should not be affected: the beta fix is applied")
	}
}

func TestAffectsNoChannelOnRunningVersion(t *testing.T) {
	// When the running version has no channel, all ranges are considered (safe default).
	advisory := Advisory{
		ID:       "GHSA-test",
		Affected: []string{"<= 2.2.0-beta"},
		Patched:  []string{"2.2.1-beta"},
	}

	// A bare version with no channel suffix: the beta range still applies (safe side).
	bare := mustParse(t, "2.1.1")
	if !advisory.Affects(bare) {
		t.Error("2.1.1 with no channel should be affected by the beta range: no range names a channel for it")
	}
}

func TestAffectsNoRangeNamesOwnChannel(t *testing.T) {
	// When no range names the running version's channel, all ranges are considered (safe default).
	advisory := Advisory{
		ID:       "GHSA-test",
		Affected: []string{"<= 2.2.0-beta"},
		Patched:  []string{"2.2.1-beta"},
	}

	// Running stable but the advisory only has a beta range: still reported (safe side).
	stable := mustParse(t, "2.1.1-stable")
	if !advisory.Affects(stable) {
		t.Error("2.1.1-stable should be affected: no range names the stable channel, stay on the safe side")
	}
}

func TestAffectsPrefixChannel(t *testing.T) {
	// Channels expressed as prefixes (stable-2.1.1) must be detected too.
	advisory := Advisory{
		ID:       "GHSA-test",
		Affected: []string{"<= stable-2.1.0", "<= beta-2.2.0"},
		Patched:  []string{"stable-2.1.1", "beta-2.2.1"},
	}

	stable := mustParse(t, "stable-2.1.1")
	if advisory.Affects(stable) {
		t.Error("stable-2.1.1 should not be affected: the stable fix is applied and the beta range must be skipped")
	}

	vulnerable := mustParse(t, "stable-2.1.0")
	if !advisory.Affects(vulnerable) {
		t.Error("stable-2.1.0 should be affected: the stable range matches")
	}
}

func TestAffectsChannelOverride(t *testing.T) {
	// The channel override (from the palier.channel label) replaces the detected channel.
	advisory := Advisory{
		ID:       "GHSA-test",
		Affected: []string{"<= 2.1.0-stable", "<= 2.2.0-beta"},
		Patched:  []string{"2.1.1-stable", "2.2.1-beta"},
	}

	// A bare tag 2.1.1 with no channel would match the beta range (safe default).
	// With the override "stable", the beta range is skipped.
	bare := mustParse(t, "2.1.1")
	if !advisory.Affects(bare) {
		t.Error("2.1.1 without override should be affected (safe default)")
	}
	if advisory.Affects(bare, "stable") {
		t.Error("2.1.1 with channel override 'stable' should not be affected: the beta range is skipped")
	}
}

func TestFixedFromChannelFiltering(t *testing.T) {
	// FixedFrom must not return a fix version from another channel.
	advisory := Advisory{
		ID:       "GHSA-test",
		Affected: []string{"<= 2.1.0-stable", "<= 2.2.0-beta"},
		Patched:  []string{"2.1.1-stable", "2.2.1-beta"},
	}

	// For 2.1.0-stable, the fix is 2.1.1-stable, not 2.2.1-beta.
	vulnerable := mustParse(t, "2.1.0-stable")
	fixed, found := FixedFrom([]Advisory{advisory}, vulnerable)
	if !found {
		t.Fatal("FixedFrom should find a fix for 2.1.0-stable")
	}
	if fixed.Tag != "2.1.1-stable" {
		t.Errorf("FixedFrom(2.1.0-stable) = %q, want %q", fixed.Tag, "2.1.1-stable")
	}
}

func TestFixedFromIgnoresOtherChannelFixes(t *testing.T) {
	// An advisory with only a beta range: the fix must not leak into the stable channel.
	advisory := Advisory{
		ID:       "GHSA-test",
		Affected: []string{"<= 2.2.0-beta"},
		Patched:  []string{"2.2.1-beta"},
	}

	// For a stable version, FixedFrom should not return the beta fix.
	stable := mustParse(t, "2.1.1-stable")
	_, found := FixedFrom([]Advisory{advisory}, stable)
	if found {
		t.Error("FixedFrom(2.1.1-stable) should not return the beta fix 2.2.1-beta")
	}
}

func TestInRangeWithFullVersionTokens(t *testing.T) {
	// The new constraint regex captures full version tokens including suffixes.
	v := mustParse(t, "2.1.1-stable")

	// "<= 2.2.0-beta" parses the bound as 2.2.0 with suffix -beta.
	// The numeric comparison still works: 2.1.1 <= 2.2.0.
	if !inRange("<= 2.2.0-beta", v) {
		t.Error("inRange(<= 2.2.0-beta, 2.1.1-stable) should be true numerically")
	}

	// "<= 2.1.0-stable" parses the bound as 2.1.0 with suffix -stable.
	// 2.1.1 > 2.1.0, so not in range.
	if inRange("<= 2.1.0-stable", v) {
		t.Error("inRange(<= 2.1.0-stable, 2.1.1-stable) should be false")
	}

	// Prefix format: "<= stable-2.1.0" must keep the <= operator.
	if inRange("<= stable-2.1.0", v) {
		t.Error("inRange(<= stable-2.1.0, 2.1.1-stable) should be false: 2.1.1 > 2.1.0")
	}
	if !inRange("<= stable-2.2.0", v) {
		t.Error("inRange(<= stable-2.2.0, 2.1.1-stable) should be true: 2.1.1 <= 2.2.0")
	}
}

func TestSplitVersionsWithSuffixes(t *testing.T) {
	// splitVersions must preserve suffixes in the parsed versions.
	versions := splitVersions("2.1.1-stable")
	if len(versions) != 1 {
		t.Fatalf("splitVersions(2.1.1-stable) returned %d versions, want 1", len(versions))
	}
	if versions[0].Suffix != "-stable" {
		t.Errorf("splitVersions(2.1.1-stable)[0].Suffix = %q, want %q", versions[0].Suffix, "-stable")
	}

	versions = splitVersions("2.2.1-beta")
	if len(versions) != 1 {
		t.Fatalf("splitVersions(2.2.1-beta) returned %d versions, want 1", len(versions))
	}
	if versions[0].Suffix != "-beta" {
		t.Errorf("splitVersions(2.2.1-beta)[0].Suffix = %q, want %q", versions[0].Suffix, "-beta")
	}
}
