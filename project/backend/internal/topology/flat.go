package topology

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"time"

	"github.com/hapiy/hapiy/internal/publicFunction"
)

// NodeKind is the flat topology node type. A "request entry" carries the
// workflow master switch and weight; a "provider" is a selectable upstream
// bound to a configured provider; a "slot" is a processing stage (requestModify,
// responseModify, etc.) that holds zero or more provider/slot child nodes.
type NodeKind string

const (
	KindRequestEntry NodeKind = "requestEntry"
	KindProvider     NodeKind = "provider"
	KindSlot         NodeKind = "slot"
	// KindSwitch is the 条件开关节点: one input, two branch outputs (是/否).
	// Its config (provider filter + header/body conditions) is opaque to the
	// engine and evaluated by the relay when routing requests.
	KindSwitch NodeKind = "switch"
)

// Wire branch labels for KindSwitch outgoing wires: 是=yes, 否=no.
const (
	BranchYes = "yes"
	BranchNo  = "no"
)

// Provider slot child-picking strategies. Strategy lives on the provider slot
// node and decides which of its eligible provider children serves a request.
const (
	StrategySequential = "sequential" // first eligible child in display order (default)
	StrategyBalanced   = "balanced"   // least in-flight child; ties rotate

	// Legacy strategy values persisted by older versions. They are still
	// accepted when loading a stored topology and behave as balanced.
	strategyLegacyRandom     = "random"
	strategyLegacyRoundRobin = "roundRobin"
)

// Node is one element of the flat topology. IDs are unique strings. A provider
// node carries the provider's configured name (resolved against the Provider
// table at plan time). A request-entry node carries the master switch and weight.
type FlatNode struct {
	ID         string          `json:"id"`
	Kind       NodeKind        `json:"kind"`
	Name       string          `json:"name,omitempty"`        // provider configured name for KindProvider (binding fallback)
	ProviderID string          `json:"provider_id,omitempty"` // for KindProvider: stable key of the provider record; survives renames
	SlotType   string          `json:"slot_type,omitempty"`   // for KindSlot
	Enabled    bool            `json:"enabled"`               // request-entry master switch / provider mini-switch / logOutput slot master switch
	Weight     float64         `json:"weight,omitempty"`      // request-entry weight in [0,1]
	Emergency  bool            `json:"emergency,omitempty"`   // 应急请求入口：普通入口无可用供应商时才参与调度
	Entries    json.RawMessage `json:"entries,omitempty"`     // for KindSlot: rule entries, opaque to the engine
	Config     json.RawMessage `json:"config,omitempty"`      // for KindSwitch: {providers:[], conditions:[]}, opaque to the engine
	DeadlineAt *int64          `json:"deadline_at,omitempty"` // slot-level optional deadline (auto-off), Unix epoch ms
	Strategy   string          `json:"strategy,omitempty"`    // provider slot child-picking strategy: sequential|balanced
}

// Wire is one directed connection in the flat topology. Branch labels the
// source-side handle of a KindSwitch wire ("yes"/"否" branch routing); other
// nodes have no branch.
type Wire struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Branch string `json:"branch,omitempty"`
}

// SwitchEvalContext is the per-request facts a 条件开关 branch decision needs:
// which provider is serving the request and which model it carries. Header /
// body conditions are NOT part of the struct — the relay captures them inside
// the SwitchEval closure (they never change during one request).
type SwitchEvalContext struct {
	ProviderID   string // serving provider record ID (empty on legacy name bindings)
	ProviderName string // serving provider node name
	Model        string // request model
}

// SwitchEval decides the branch a 条件开关 node takes for one request.
// It receives the switch's raw config and returns true for the 是 (yes)
// branch, false for 否. A nil eval keeps the legacy behaviour: follow the
// first outgoing wire (which is the 是 branch when wired first).
type SwitchEval func(config json.RawMessage, ctx SwitchEvalContext) bool

// Topology is the flat, non-nested representation of the canvas: a flat node
// list plus a flat wire list. The user edits nodes/wires; dispatch reads the
// active request entries and walks the wires to pick a provider and its chain.
type Topology struct {
	Nodes []FlatNode `json:"nodes"`
	Wires []Wire     `json:"wires"`
}

// ProviderRef is the minimal provider facts dispatch needs to decide whether a
// provider node can serve a request.
type ProviderRef struct {
	ID       string // provider record ID (stable).
	Name     string
	Status   bool // Provider table status
	Disabled bool
	Enabled  bool // provider node mini-switch in its slot
	Workflow bool // master-switch activation (derived from its request entry)
	Models   map[string]struct{}
	// ModelPaths maps model name -> declared endpoint paths. A model
	// missing here falls back to Paths; both empty = any path.
	ModelPaths map[string]map[string]struct{}
	Paths      map[string]struct{} // provider-level fallback paths; empty set = any
}

// refKey returns the identifier a provider node binds to: its stored
// provider_id when present (rename-safe), else its configured name. Lookups
// must use the same key on both sides of the binding.
func refKey(n FlatNode) string {
	if n.ProviderID != "" {
		return n.ProviderID
	}
	return n.Name
}

// Chain is one complete, runnable single-line pipeline starting at a provider.
// It is what dispatch returns: the chosen provider plus the ordered slot types
// that follow it in the wiring.
type Chain struct {
	ProviderID   string   // provider node ID (KindProvider)
	ProviderName string   // configured provider name
	Weight       float64  // request-entry weight
	SlotTypes    []string // slot types reachable after the provider, in wire order
}

// ValidateTopology checks the flat model's structural invariants: node IDs are
// unique, wire endpoints exist, no self-loops, and every node has at most one
// outgoing wire (the output-single constraint). It returns an error for any
// illegal topology so bad data never reaches dispatch.
func ValidateTopology(t *Topology) error {
	if t == nil {
		return fmt.Errorf("topology is nil")
	}
	nodes := make(map[string]FlatNode, len(t.Nodes))
	for _, n := range t.Nodes {
		if n.ID == "" {
			return fmt.Errorf("node has empty id")
		}
		if _, dup := nodes[n.ID]; dup {
			return fmt.Errorf("duplicate node id %q", n.ID)
		}
		switch n.Kind {
		case KindRequestEntry, KindProvider, KindSlot, KindSwitch:
		default:
			return fmt.Errorf("node %q has unknown kind %q", n.ID, n.Kind)
		}
		if n.Kind == KindRequestEntry {
			if n.Weight < 0 || n.Weight > 1 {
				return fmt.Errorf("request entry %q weight must be in [0,1], got %v", n.ID, n.Weight)
			}
		}
		if n.Strategy != "" && !validStrategy(n.Strategy) {
			return fmt.Errorf("node %q has unknown strategy %q", n.ID, n.Strategy)
		}
		if n.Kind == KindSlot && n.SlotType == "concurrency" {
			if err := validateConcurrencySlotEntries(n); err != nil {
				return err
			}
		}
		nodes[n.ID] = n
	}
	for _, w := range t.Wires {
		if w.Source == "" || w.Target == "" {
			return fmt.Errorf("wire has empty endpoint")
		}
		if w.Source == w.Target {
			return fmt.Errorf("self-loop on node %q", w.Source)
		}
		src, ok := nodes[w.Source]
		if !ok {
			return fmt.Errorf("wire references unknown source %q", w.Source)
		}
		if _, ok := nodes[w.Target]; !ok {
			return fmt.Errorf("wire references unknown target %q", w.Target)
		}
		if w.Branch != "" {
			if src.Kind != KindSwitch {
				return fmt.Errorf("wire %q→%q has branch %q but source is not a switch node", w.Source, w.Target, w.Branch)
			}
			if w.Branch != BranchYes && w.Branch != BranchNo {
				return fmt.Errorf("wire %q→%q has unknown branch %q", w.Source, w.Target, w.Branch)
			}
		}
	}
	// Outgoing-wire constraint: a switch node may emit exactly its two branch
	// wires (是/否, distinct targets); every other node has at most one.
	outCount := make(map[string]int, len(nodes))
	for _, w := range t.Wires {
		outCount[w.Source]++
	}
	for id, count := range outCount {
		limit := 1
		if nodes[id].Kind == KindSwitch {
			limit = 2
		}
		if count > limit {
			return fmt.Errorf("node %q has %d outgoing wires; at most %d allowed", id, count, limit)
		}
	}
	// A switch must not send both branches to the same node (that would make
	// the branch meaningless), and its two wires must carry distinct branches.
	branchByPair := make(map[string]string)
	for _, w := range t.Wires {
		if nodes[w.Source].Kind != KindSwitch {
			continue
		}
		if w.Branch == "" {
			return fmt.Errorf("switch wire %q→%q is missing a branch label", w.Source, w.Target)
		}
		key := w.Source + "→" + w.Target
		if prior, exists := branchByPair[key]; exists {
			return fmt.Errorf("switch node %q has two wires into %q (branches %q/%q)", w.Source, w.Target, prior, w.Branch)
		}
		branchByPair[key] = w.Branch
	}
	return nil
}

// NormalizeFlatTopology repairs flat documents written before provider slots
// always carried a `slot → provider` wire. Provider membership is stored by
// adjacency (a provider node belongs to the provider slot right before it in
// the node list), so a slot whose cards are adjacent but has no outgoing wire
// is the minimal topology 请求入口 → 供应商插槽 → 供应商 — but dispatch walks
// wires only and would dead-end at the slot. This adds `slot → primary` for
// every child-bearing provider slot without an outgoing wire, where primary is
// the first enabled child (falling back to the first child), matching the
// canvas serializer's choice. Idempotent: slots that already wire somewhere
// are left untouched.
func NormalizeFlatTopology(t *Topology) {
	if t == nil {
		return
	}
	hasOutgoing := make(map[string]bool, len(t.Wires))
	for _, w := range t.Wires {
		hasOutgoing[w.Source] = true
	}
	for _, n := range t.Nodes {
		if n.Kind != KindSlot || n.SlotType != "provider" || hasOutgoing[n.ID] {
			continue
		}
		children := providerChildren(t, n.ID)
		if len(children) == 0 {
			continue
		}
		primary := children[0]
		for _, child := range children {
			if child.Enabled {
				primary = child
				break
			}
		}
		t.Wires = append(t.Wires, Wire{Source: n.ID, Target: primary.ID})
		hasOutgoing[n.ID] = true
	}
}

// activeRequestEntries returns the enabled request entries with positive weight.
func activeRequestEntries(t *Topology) []FlatNode {
	entries := make([]FlatNode, 0)
	for _, n := range t.Nodes {
		if n.Kind == KindRequestEntry && n.Enabled && n.Weight > 0 {
			entries = append(entries, n)
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	return entries
}

// activeRequestEntriesOfLane returns the enabled request entries with positive
// weight restricted to one lane: emergency=false keeps normal entries,
// emergency=true keeps 应急请求入口 only.
func activeRequestEntriesOfLane(t *Topology, emergency bool) []FlatNode {
	entries := make([]FlatNode, 0)
	for _, n := range activeRequestEntries(t) {
		if n.Emergency == emergency {
			entries = append(entries, n)
		}
	}
	return entries
}

// HasEmergencyEntries reports whether the topology declares any request entry
// as 应急请求入口 (regardless of enabled state).
func HasEmergencyEntries(t *Topology) bool {
	if t == nil {
		return false
	}
	for _, n := range t.Nodes {
		if n.Kind == KindRequestEntry && n.Emergency {
			return true
		}
	}
	return false
}

// EntryIsEmergency reports whether the entry node with the given id is an
// 应急请求入口. Unknown ids (or no topology) count as normal so legacy
// affinity triples keep their existing stale-entry handling.
func EntryIsEmergency(t *Topology, entryID string) bool {
	if t == nil || entryID == "" {
		return false
	}
	n, ok := nodeByID(t, entryID)
	return ok && n.Kind == KindRequestEntry && n.Emergency
}

// outgoing returns the single target a node connects to, or "".
func outgoing(t *Topology, id string) string {
	for _, w := range t.Wires {
		if w.Source == id {
			return w.Target
		}
	}
	return ""
}

// switchOutgoing returns the target the wire from a node routes to. For a
// 条件开关 node it resolves the branch via eval (true = 是, false = 否); any
// other node keeps the single-output constraint. A nil eval (or a branch that
// has no wire) falls back to the first outgoing wire.
func switchOutgoing(t *Topology, id string, ctx SwitchEvalContext, eval SwitchEval) string {
	yesTarget := ""
	noTarget := ""
	first := ""
	for _, w := range t.Wires {
		if w.Source != id {
			continue
		}
		if first == "" {
			first = w.Target
		}
		switch w.Branch {
		case BranchYes:
			if yesTarget == "" {
				yesTarget = w.Target
			}
		case BranchNo:
			if noTarget == "" {
				noTarget = w.Target
			}
		}
	}
	if eval == nil {
		return first
	}
	node, ok := nodeByID(t, id)
	if !ok {
		return first
	}
	if eval(node.Config, ctx) {
		if yesTarget != "" {
			return yesTarget
		}
	} else if noTarget != "" {
		return noTarget
	}
	return first
}

// switchBranchNext routes through KindSwitch nodes via eval, non-switch nodes
// keep the single-output walk.
func switchBranchNext(t *Topology, cur string, ctx SwitchEvalContext, eval SwitchEval) string {
	if node, ok := nodeByID(t, cur); ok && node.Kind == KindSwitch {
		return switchOutgoing(t, cur, ctx, eval)
	}
	return outgoing(t, cur)
}

// collectChain walks from a provider node along the output wires, collecting
// the slot types it passes through until a node with no outgoing wire (or a
// non-slot) is reached. 条件开关 nodes choose their branch per request.
func collectChain(t *Topology, provider FlatNode, model string, eval SwitchEval) []string {
	slotTypes := make([]string, 0)
	ctx := SwitchEvalContext{ProviderID: provider.ProviderID, ProviderName: provider.Name, Model: model}
	cur := provider.ID
	visited := map[string]bool{cur: true}
	for {
		next := switchBranchNext(t, cur, ctx, eval)
		if next == "" {
			break
		}
		if visited[next] {
			break
		}
		visited[next] = true
		node, ok := nodeByID(t, next)
		if !ok {
			break
		}
		if node.Kind == KindSlot && node.SlotType != "" {
			slotTypes = append(slotTypes, node.SlotType)
		}
		cur = next
	}
	return slotTypes
}

func slotNodeIDsInPath(t *Topology, entryID, providerID, model string, eval SwitchEval) []string {
	path := BuildRequestPath(t, entryID, providerID, model, eval)
	ids := make([]string, 0, len(path))
	for _, id := range path {
		node, ok := nodeByID(t, id)
		if ok && node.Kind == KindSlot && node.SlotType != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func nodeByID(t *Topology, id string) (FlatNode, bool) {
	for _, n := range t.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return FlatNode{}, false
}

// EligibleProvider is a provider node that can serve the request, tagged with
// its entry weight and its stable binding.
type EligibleProvider struct {
	Node        FlatNode
	Name        string
	ProviderID  string // stable provider record id; empty on legacy name-only bindings
	Weight      float64
	Chain       []string
	SlotNodeIDs []string
	// EntryID is the request entry whose workflow selected this provider,
	// so callers can reconstruct the exact node path the request traverses.
	EntryID string
	// SlotID is the owning provider slot node id ("" for a provider wired
	// directly under a request entry). It scopes round-robin rotation.
	SlotID string
	// Strategy is the owning provider slot's child-picking strategy, used
	// only for the DEFAULT pick when no channel-affinity hint applies.
	Strategy string
}

// FindEligibleProviders walks the active request entries and returns every
// provider node reachable from them that can serve the request. Each entry's
// downstream providers are tagged with the entry's weight. A provider must be
// enabled (mini-switch), its configured provider must be Status-enabled and
// match the model, and (when endpoints are declared for the model or the
// provider) the request path.
// ALL eligible providers of a provider slot are returned in display order —
// the slot's strategy only decides the default pick among them (see
// PickEligibleProvider); channel affinity is free to reuse any of them.
func FindEligibleProviders(t *Topology, refs map[string]ProviderRef, model, path string, eval SwitchEval) ([]EligibleProvider, error) {
	if err := ValidateTopology(t); err != nil {
		return nil, err
	}
	return findEligibleFromEntries(t, refs, model, path, activeRequestEntries(t), eval), nil
}

// FindEligibleProvidersOfLane is FindEligibleProviders restricted to one lane:
// emergency=false walks normal request entries only, emergency=true walks
// 应急请求入口 only.
func FindEligibleProvidersOfLane(t *Topology, refs map[string]ProviderRef, model, path string, emergency bool, eval SwitchEval) ([]EligibleProvider, error) {
	if err := ValidateTopology(t); err != nil {
		return nil, err
	}
	return findEligibleFromEntries(t, refs, model, path, activeRequestEntriesOfLane(t, emergency), eval), nil
}

func findEligibleFromEntries(t *Topology, refs map[string]ProviderRef, model, path string, entries []FlatNode, eval SwitchEval) []EligibleProvider {
	result := make([]EligibleProvider, 0)
	seen := map[string]bool{}
	for _, entry := range entries {
		// Walk from the entry through provider slots / provider nodes. The
		// entry's output is the first hop; follow until we hit provider nodes.
		cur := outgoing(t, entry.ID)
		visited := map[string]bool{entry.ID: true}
		for cur != "" && !visited[cur] {
			visited[cur] = true
			node, ok := nodeByID(t, cur)
			if !ok {
				break
			}
			if node.Kind == KindProvider {
				slotID, _ := slotRunFor(t, refs, node, model, path)
				var pickable []FlatNode
				if slotID != "" {
					if slot, ok := nodeByID(t, slotID); !ok || !SlotActive(slot, time.Now().UnixMilli()) {
						break
					}
					for _, child := range providerChildren(t, slotID) {
						if providerEligible(refs, child, model, path) {
							pickable = append(pickable, child)
						}
					}
				} else if providerEligible(refs, node, model, path) {
					pickable = []FlatNode{node}
				}
				strategy := slotStrategy(t, slotID)
				for _, p := range pickable {
					key := p.ID + ":" + entry.ID
					if seen[key] {
						continue
					}
					seen[key] = true
					result = append(result, EligibleProvider{
						Node:        p,
						Name:        p.Name,
						ProviderID:  p.ProviderID,
						Weight:      entry.Weight,
						Chain:       collectChain(t, p, model, eval),
						SlotNodeIDs: slotNodeIDsInPath(t, entry.ID, p.ID, model, eval),
						EntryID:     entry.ID,
						SlotID:      slotID,
						Strategy:    strategy,
					})
				}
				break
			}
			cur = outgoing(t, cur)
		}
	}
	return result
}

// PickEligibleProvider selects the default provider for a request that has no
// channel-affinity hint. It picks the request entry by weight (only entries
// with at least one eligible provider participate), then applies the owning
// provider slot's strategy among that entry's providers: sequential picks the
// first in display order, balanced picks a provider with the fewest in-flight
// requests (ties rotate so idle providers share traffic evenly). inFlight may
// be nil, in which case every provider counts as idle. Returns false when the
// set is empty.
func PickEligibleProvider(eligible []EligibleProvider, inFlight func(providerID string) int) (EligibleProvider, bool) {
	if len(eligible) == 0 {
		return EligibleProvider{}, false
	}
	// Group by entry, preserving display order (first occurrence).
	var entryIDs []string
	byEntry := map[string][]EligibleProvider{}
	for _, c := range eligible {
		if _, ok := byEntry[c.EntryID]; !ok {
			entryIDs = append(entryIDs, c.EntryID)
		}
		byEntry[c.EntryID] = append(byEntry[c.EntryID], c)
	}
	pickedEntry := entryIDs[0]
	if len(entryIDs) > 1 {
		total := 0.0
		for _, id := range entryIDs {
			total += byEntry[id][0].Weight
		}
		if total > 0 {
			roll := rand.Float64()
			cum := 0.0
			for _, id := range entryIDs {
				cum += byEntry[id][0].Weight
				if roll*total <= cum {
					pickedEntry = id
					break
				}
			}
		}
	}
	cands := byEntry[pickedEntry]
	switch normalizeStrategy(cands[0].Strategy) {
	case StrategyBalanced:
		return pickLeastLoaded(cands, inFlight), true
	default:
		return cands[0], true
	}
}

// pickLeastLoaded returns the candidate with the fewest in-flight requests.
// Candidates tied at the minimum rotate through the slot's round-robin cursor,
// so an idle slot spreads requests instead of always serving from the first
// child (which is what sequential does).
func pickLeastLoaded(cands []EligibleProvider, inFlight func(providerID string) int) EligibleProvider {
	load := func(c EligibleProvider) int {
		if inFlight == nil {
			return 0
		}
		return inFlight(c.ProviderID)
	}
	min := load(cands[0])
	tied := []int{0}
	for i := 1; i < len(cands); i++ {
		switch l := load(cands[i]); {
		case l < min:
			min = l
			tied = []int{i}
		case l == min:
			tied = append(tied, i)
		}
	}
	if len(tied) == 1 {
		return cands[tied[0]]
	}
	return cands[tied[roundRobinIndex(cands[0].SlotID, len(tied))]]
}

// normalizeStrategy collapses stored strategy values onto the two supported
// strategies. Legacy random/roundRobin configurations map to balanced;
// anything unknown behaves as sequential.
func normalizeStrategy(s string) string {
	switch s {
	case StrategyBalanced, strategyLegacyRandom, strategyLegacyRoundRobin:
		return StrategyBalanced
	default:
		return StrategySequential
	}
}

func providerSupports(ref ProviderRef, model, path string) bool {
	if len(ref.Models) > 0 {
		if _, ok := ref.Models[model]; !ok {
			return false
		}
	}
	// A declared "/v1/x" matches a bare "/x" request and vice versa, so the
	// single /proxy entry serves both spellings.
	folded := publicfunction.FoldV1Path(path)
	if modelPaths, ok := ref.ModelPaths[model]; ok && len(modelPaths) > 0 {
		if _, ok := modelPaths[path]; ok {
			return true
		}
		_, ok := modelPaths[folded]
		return ok
	}
	if len(ref.Paths) > 0 {
		if _, ok := ref.Paths[path]; ok {
			return true
		}
		if _, ok := ref.Paths[folded]; !ok {
			return false
		}
	}
	return true
}

// BuildRequestPath walks the output wire chain starting at a request entry
// and returns every node ID it passes through, including the provider child
// and each slot node. 条件开关 nodes choose their branch per request, so the
// path reflects the branch the request actually took. This is the exact node
// path a dispatched request traverses (request entry -> provider entries ->
// slots), used by the dashboard to light the flow path without re-deriving it
// from the live topology, which may change after the request starts.
func BuildRequestPath(t *Topology, entryID, providerID, model string, eval SwitchEval) []string {
	if t == nil || entryID == "" || providerID == "" {
		return nil
	}
	ctx := SwitchEvalContext{Model: model}
	if providerNode, ok := nodeByID(t, providerID); ok {
		ctx.ProviderID = providerNode.ProviderID
		ctx.ProviderName = providerNode.Name
	}
	path := make([]string, 0, 8)
	seen := map[string]bool{}
	cur := entryID
	for cur != "" && !seen[cur] {
		seen[cur] = true
		path = append(path, cur)
		if cur == providerID {
			cur = switchBranchNext(t, cur, ctx, eval)
			continue
		}
		if node, ok := nodeByID(t, cur); ok && node.Kind == KindSlot && node.SlotType == "provider" {
			cur = providerID
			continue
		}
		cur = switchBranchNext(t, cur, ctx, eval)
	}
	return path
}

func FindProviderSlotAlternatives(t *Topology, refs map[string]ProviderRef, model, path, entryID, providerID string, eval SwitchEval) []EligibleProvider {
	if t == nil || entryID == "" || providerID == "" {
		return nil
	}
	cur := outgoing(t, entryID)
	visited := map[string]bool{entryID: true}
	for cur != "" && !visited[cur] {
		visited[cur] = true
		node, ok := nodeByID(t, cur)
		if !ok {
			return nil
		}
		if node.Kind == KindSlot && node.SlotType == "provider" {
			result := make([]EligibleProvider, 0)
			for _, child := range providerChildren(t, node.ID) {
				if !providerEligible(refs, child, model, path) {
					continue
				}
				result = append(result, EligibleProvider{Node: child, Name: child.Name, ProviderID: child.ProviderID, Chain: collectChain(t, child, model, eval), SlotNodeIDs: slotNodeIDsInPath(t, entryID, child.ID, model, eval), EntryID: entryID})
			}
			return result
		}
		if node.Kind == KindProvider && node.ID == providerID {
			return nil
		}
		cur = outgoing(t, cur)
	}
	return nil
}

func providerChildren(t *Topology, slotID string) []FlatNode {
	children := make([]FlatNode, 0)
	for index, node := range t.Nodes {
		if node.ID != slotID {
			continue
		}
		for _, child := range t.Nodes[index+1:] {
			if child.Kind != KindProvider {
				break
			}
			children = append(children, child)
		}
		break
	}
	return children
}

// providerEligible reports whether the provider node can serve the request:
// its bound provider must be present and Status-enabled, the node's own
// mini-switch must be on, and it must support the model (and path).
func providerEligible(refs map[string]ProviderRef, node FlatNode, model, path string) bool {
	ref, ok := providerUsable(refs, node)
	return ok && providerSupports(ref, model, path)
}

// providerUsable reports whether a wired provider node may serve requests at
// all: the node switch, the provider's status and workflow switches are on and
// the provider is not auto-disabled.
func providerUsable(refs map[string]ProviderRef, node FlatNode) (ProviderRef, bool) {
	ref, ok := refs[refKey(node)]
	if !ok || !ref.Status || ref.Disabled || !node.Enabled || !ref.Enabled || !ref.Workflow {
		return ProviderRef{}, false
	}
	return ref, true
}

// ReachableProviderIDs returns the configured provider IDs the current wiring
// can route to: every provider reachable from an enabled request entry whose
// node and provider switches are on. Model and endpoint filters are not
// applied; the console chat picker uses this to stop offering providers the
// topology has dropped.
func ReachableProviderIDs(t *Topology, refs map[string]ProviderRef) map[string]bool {
	out := make(map[string]bool)
	if t == nil {
		return out
	}
	for _, entry := range activeRequestEntries(t) {
		cur := outgoing(t, entry.ID)
		visited := map[string]bool{entry.ID: true}
		for cur != "" && !visited[cur] {
			visited[cur] = true
			node, ok := nodeByID(t, cur)
			if !ok {
				break
			}
			switch node.Kind {
			case KindSlot:
				if node.SlotType == "provider" {
					for _, child := range providerChildren(t, node.ID) {
						if ref, ok := providerUsable(refs, child); ok {
							out[ref.ID] = true
						}
					}
				}
			case KindProvider:
				if ref, ok := providerUsable(refs, node); ok {
					out[ref.ID] = true
				}
			}
			cur = outgoing(t, cur)
		}
	}
	return out
}

func validStrategy(s string) bool {
	switch s {
	case StrategySequential, StrategyBalanced, strategyLegacyRandom, strategyLegacyRoundRobin:
		return true
	}
	return false
}

// slotRunFor returns the containing provider slot's ID ("" when node is not
// inside a provider slot) and every eligible provider child of that slot in
// display order, starting at the wire-landed node. The array adjacency and
// stop rules mirror the old sequential fallback: children are the providers
// listed directly after the slot until a non-provider node appears.
func slotRunFor(t *Topology, refs map[string]ProviderRef, node FlatNode, model, path string) (string, []FlatNode) {
	idx := -1
	slotID := ""
	for i, n := range t.Nodes {
		if n.ID == node.ID {
			idx = i
			break
		}
		if n.Kind == KindSlot && n.SlotType == "provider" {
			slotID = n.ID
		}
		if n.Kind == KindRequestEntry {
			slotID = ""
		}
	}
	if idx < 0 {
		return "", nil
	}
	// The owning provider slot must be currently active (master switch on and
	// any deadline not yet passed); otherwise no child may be picked at all.
	if slotID != "" {
		if slot, ok := nodeByID(t, slotID); ok && !SlotActive(slot, time.Now().UnixMilli()) {
			return "", nil
		}
	}
	pickable := make([]FlatNode, 0, 2)
	if providerEligible(refs, node, model, path) {
		pickable = append(pickable, node)
	}
	for i := idx + 1; i < len(t.Nodes); i++ {
		n := t.Nodes[i]
		if n.Kind != KindProvider {
			break
		}
		if providerEligible(refs, n, model, path) {
			pickable = append(pickable, n)
		}
	}
	return slotID, pickable
}

func slotStrategy(t *Topology, slotID string) string {
	if slotID == "" {
		return ""
	}
	for _, n := range t.Nodes {
		if n.ID == slotID && n.Kind == KindSlot {
			return n.Strategy
		}
	}
	return ""
}

var (
	rrMu   sync.Mutex
	rrNext = map[string]int{}
)

func roundRobinIndex(slotID string, n int) int {
	rrMu.Lock()
	defer rrMu.Unlock()
	i := rrNext[slotID] % n
	rrNext[slotID]++
	return i
}

// ResetRoundRobinForTest clears the per-slot round-robin cursors.
func ResetRoundRobinForTest() {
	rrMu.Lock()
	defer rrMu.Unlock()
	rrNext = map[string]int{}
}

// DuplicateActivation is one provider that is reachable from more than one
// enabled request entry, which the system forbids (a provider may only be
// active in a single workflow).
type DuplicateActivation struct {
	ProviderName string
	EntryIDs     []string
}

// FindDuplicateActivations walks the enabled normal request entries and
// reports any provider reachable from more than one of them. It is the source
// of truth for the frontend's "同一个 Provider 不能在多个工作流中被激活" rule.
// 应急请求入口 are exempt: the same provider may be activated under a normal
// entry and an 应急 entry at the same time.
func FindDuplicateActivations(t *Topology) []DuplicateActivation {
	entryProvider := map[string]string{}
	conflicts := map[string][]string{}
	entries := activeRequestEntriesOfLane(t, false)
	for _, entry := range entries {
		cur := outgoing(t, entry.ID)
		visited := map[string]bool{entry.ID: true}
		for cur != "" && !visited[cur] {
			visited[cur] = true
			node, ok := nodeByID(t, cur)
			if !ok {
				break
			}
			if node.Kind == KindProvider {
				key := refKey(node)
				if prior, exists := entryProvider[key]; exists && prior != entry.ID {
					conflicts[node.Name] = append(conflicts[node.Name], entry.ID)
				} else if !exists {
					entryProvider[key] = entry.ID
				}
				break
			}
			cur = outgoing(t, cur)
		}
	}
	result := make([]DuplicateActivation, 0, len(conflicts))
	for name, ids := range conflicts {
		result = append(result, DuplicateActivation{ProviderName: name, EntryIDs: ids})
	}
	return result
}

// SlotActive reports whether a slot node is currently effective: the master
// switch is on and, when a deadline is set, the deadline is still in the
// future. A nil deadline means the slot stays on indefinitely.
func SlotActive(n FlatNode, now int64) bool {
	if !n.Enabled {
		return false
	}
	return n.DeadlineAt == nil || *n.DeadlineAt > now
}

// validateConcurrencySlotEntries enforces the 并发控制 slot's "at most one
// executor" rule: the slot config is a single sliding window, so multiple
// entries would be redundant (and would each try to own the same bucket). An
// empty or missing entries list is a valid "no rule yet" state; a single
// entry is the only accepted shape.
func validateConcurrencySlotEntries(n FlatNode) error {
	if len(n.Entries) == 0 || string(n.Entries) == "null" || string(n.Entries) == "{}" {
		return nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(n.Entries, &entries); err != nil {
		return fmt.Errorf("node %q concurrency slot entries must be a JSON array: %w", n.ID, err)
	}
	if len(entries) > 1 {
		return fmt.Errorf("node %q concurrency slot allows at most one executor, got %d", n.ID, len(entries))
	}
	return nil
}
