// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	canonicalRepoIDPattern = regexp.MustCompile(`^repository:r_[0-9a-f]{8}$`)
	fullCommitSHAPattern   = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

type goReachabilityTarget struct {
	ScopeID          string `json:"scope_id"`
	TargetKind       string `json:"target_kind"`
	RepositoryID     string `json:"repository_id"`
	SourceCommitSHA  string `json:"source_commit_sha"`
	CloneURL         string `json:"clone_url"`
	AcceptanceUnitID string `json:"acceptance_unit_id"`
}

func (t goReachabilityTarget) validate() error {
	repoID, ok := parseGoReachabilityScopeID(t.ScopeID)
	if !ok {
		return errors.New("go reachability target scope id is not canonical")
	}
	if t.RepositoryID != repoID {
		return errors.New("go reachability target repository id does not match scope id")
	}
	if t.AcceptanceUnitID != "" && t.AcceptanceUnitID != t.ScopeID {
		return errors.New("go reachability target acceptance unit does not match scope id")
	}
	if t.TargetKind != "repository" {
		return errors.New("go reachability target kind must be repository")
	}
	if !fullCommitSHAPattern.MatchString(t.SourceCommitSHA) {
		return errors.New("go reachability target source commit is not a full object name")
	}
	if !validHTTPSCloneURL(t.CloneURL) {
		return errors.New("go reachability target clone url is not a canonical https remote")
	}
	return nil
}

func (t goReachabilityTarget) installationKey() string {
	rest := strings.TrimPrefix(t.CloneURL, "https://")
	segments := strings.SplitN(rest, "/", 3)
	if len(segments) < 2 {
		return ""
	}
	return installationOwnerKeyPrefix + strings.ToLower(segments[0]+"/"+segments[1])
}

func validHTTPSCloneURL(raw string) bool {
	rest, ok := strings.CutPrefix(raw, "https://")
	if !ok || strings.ContainsAny(raw, "?#@ \t\r\n") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Port() != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	segments := strings.Split(rest, "/")
	if len(segments) < 3 {
		return false
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func parseGoReachabilityScopeID(scopeID string) (string, bool) {
	repoID, ok := strings.CutPrefix(strings.TrimSpace(scopeID), goReachabilityScopePrefix)
	if !ok || !canonicalRepoIDPattern.MatchString(repoID) {
		return "", false
	}
	return repoID, true
}

func resolveGoReachabilityTarget(requestedScopeSetJSON, scopeID string) (goReachabilityTarget, error) {
	trimmed := strings.TrimSpace(requestedScopeSetJSON)
	if trimmed == "" {
		return goReachabilityTarget{}, errors.New("empty requested scope set")
	}
	var doc struct {
		Targets []goReachabilityTarget `json:"targets"`
	}
	if err := json.Unmarshal([]byte(trimmed), &doc); err != nil {
		return goReachabilityTarget{}, errors.New("requested scope set is not parsable")
	}
	var matched *goReachabilityTarget
	for i := range doc.Targets {
		if doc.Targets[i].ScopeID != scopeID {
			continue
		}
		if matched != nil {
			return goReachabilityTarget{}, errors.New("requested scope set entry is ambiguous")
		}
		matched = &doc.Targets[i]
	}
	if matched == nil {
		return goReachabilityTarget{}, errors.New("requested scope set has no entry for scope")
	}
	if err := matched.validate(); err != nil {
		return goReachabilityTarget{}, err
	}
	return *matched, nil
}

type slotScopeEntry struct {
	ScopeID string            `json:"scope_id"`
	Queries []childScopeQuery `json:"queries"`
	CVEIDs  []string          `json:"cve_ids"`
}

func decodeSlotScopeEntries(requestedScopeSetJSON string) ([]slotScopeEntry, error) {
	trimmed := strings.TrimSpace(requestedScopeSetJSON)
	if trimmed == "" {
		return nil, errors.New("empty requested scope set")
	}
	var obj struct {
		Targets []slotScopeEntry `json:"targets"`
	}
	if err := json.Unmarshal([]byte(trimmed), &obj); err == nil && obj.Targets != nil {
		return obj.Targets, nil
	}
	var bare []slotScopeEntry
	if err := json.Unmarshal([]byte(trimmed), &bare); err != nil {
		return nil, errors.New("unparsable requested scope set")
	}
	return bare, nil
}

func matchSlotScopeEntry(entries []slotScopeEntry, scopeID string) (*slotScopeEntry, error) {
	var matched *slotScopeEntry
	for i := range entries {
		if strings.TrimSpace(entries[i].ScopeID) != scopeID {
			continue
		}
		if matched != nil {
			return nil, errors.New("ambiguous requested scope set entry")
		}
		matched = &entries[i]
	}
	if matched == nil {
		return nil, errors.New("no requested scope set entry for scope")
	}
	return matched, nil
}

func resolveSlotScopeQueries(requestedScopeSetJSON, scopeID, fallbackEcosystem string) ([]childScopeQuery, error) {
	entries, err := decodeSlotScopeEntries(requestedScopeSetJSON)
	if err != nil {
		return nil, err
	}
	matched, err := matchSlotScopeEntry(entries, scopeID)
	if err != nil {
		return nil, err
	}
	if len(matched.Queries) == 0 {
		return nil, errors.New("requested scope set entry carries no queries")
	}
	if len(matched.Queries) > maxScopeQueries {
		return nil, fmt.Errorf("requested scope set entry carries %d queries, over %d cap", len(matched.Queries), maxScopeQueries)
	}
	out := make([]childScopeQuery, 0, len(matched.Queries))
	for _, q := range matched.Queries {
		pkg := strings.TrimSpace(q.Package)
		ver := strings.TrimSpace(q.Version)
		if pkg == "" || ver == "" {
			return nil, errors.New("requested scope set entry carries blank package or version")
		}
		eco := strings.ToLower(strings.TrimSpace(q.Ecosystem))
		if eco == "" {
			eco = strings.ToLower(strings.TrimSpace(fallbackEcosystem))
		}
		if eco == "" {
			return nil, errors.New("requested scope set entry carries no ecosystem")
		}
		out = append(out, childScopeQuery{Ecosystem: eco, Package: pkg, Version: ver})
	}
	return out, nil
}

func resolveSlotScopeCVEIDs(requestedScopeSetJSON, scopeID string) ([]string, error) {
	entries, err := decodeSlotScopeEntries(requestedScopeSetJSON)
	if err != nil {
		return nil, err
	}
	matched, err := matchSlotScopeEntry(entries, scopeID)
	if err != nil {
		return nil, err
	}
	if len(matched.CVEIDs) == 0 {
		return nil, errors.New("requested scope set entry carries no cve ids")
	}
	if len(matched.CVEIDs) > maxScopeCVEIDs {
		return nil, fmt.Errorf("requested scope set entry carries %d cve ids, over %d cap", len(matched.CVEIDs), maxScopeCVEIDs)
	}
	out := make([]string, 0, len(matched.CVEIDs))
	for _, id := range matched.CVEIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return nil, errors.New("requested scope set entry carries blank cve id")
		}
		out = append(out, trimmed)
	}
	return out, nil
}

func parseDerivedOSVSlotScope(scopeID string) (string, bool) {
	parsed, err := url.Parse(scopeID)
	if err != nil || parsed.Scheme != "vuln-intel" || parsed.Host != "osv" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	parts := strings.Split(strings.Trim(parsed.EscapedPath(), "/"), "/")
	if len(parts) != 4 || parts[1] != "_slot" {
		return "", false
	}
	eco, err := url.PathUnescape(parts[0])
	if err != nil || strings.TrimSpace(eco) == "" {
		return "", false
	}
	slot, ok := parseCanonicalNonNegativeInt(parts[2])
	if !ok || slot >= derivedOSVVirtualSlotCount {
		return "", false
	}
	if _, ok := parseCanonicalNonNegativeInt(parts[3]); !ok {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(eco)), true
}

func isEPSSFindingsSlotScope(scopeID string) bool {
	if !strings.HasPrefix(scopeID, vulnIntelScopePrefix) || strings.ContainsAny(scopeID, "?#") {
		return false
	}
	parsed, err := url.Parse(scopeID)
	if err != nil || parsed.Scheme != "vuln-intel" || parsed.Host != "first_epss" || parsed.User != nil {
		return false
	}
	path, ok := strings.CutPrefix(parsed.EscapedPath(), "/")
	if !ok {
		return false
	}
	parts := strings.Split(path, "/")
	if len(parts) != 3 || parts[0] != "_slot" {
		return false
	}
	bucket, ok := parseCanonicalNonNegativeInt(parts[1])
	if !ok || bucket >= derivedEPSSVirtualSlotCount {
		return false
	}
	_, ok = parseCanonicalNonNegativeInt(parts[2])
	return ok
}

func parseCanonicalNonNegativeInt(s string) (int, bool) {
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 || strconv.Itoa(v) != s {
		return 0, false
	}
	return v, true
}
