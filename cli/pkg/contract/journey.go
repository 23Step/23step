package contract

// BranchNode is one timeline entry used to rebuild the journey graph.
type BranchNode struct {
	Kind         string
	Branch       string
	ParentBranch string
	ForkKind     string
	ForkBranch   string
	ForkSeq      int
	Join         bool
}

// BuildBranches collects one record per actor. Entries with no branch are a single line
// and produce no graph.
func BuildBranches(nodes []BranchNode) []Branch {
	seen := map[string]*Branch{}
	var order []string
	multi := false
	for _, n := range nodes {
		id := n.Branch
		if id == "" {
			id = "main"
		} else {
			multi = true
		}
		b, ok := seen[id]
		if !ok {
			b = &Branch{ID: id, Parent: n.ParentBranch}
			seen[id] = b
			order = append(order, id)
		}
		if b.Parent == "" && n.ParentBranch != "" {
			b.Parent = n.ParentBranch
		}
		if b.Fork == nil && n.ForkSeq > 0 && (n.ForkKind == "frame" || n.ForkKind == "command") {
			from := n.ForkBranch
			if from == "" {
				from = n.ParentBranch
			}
			if from == "" {
				from = "main"
			}
			b.Fork = &Fork{Kind: n.ForkKind, Branch: from, Seq: n.ForkSeq}
		}
		if n.Join {
			b.Join = true
		}
	}
	if !multi {
		return nil
	}
	out := make([]Branch, 0, len(order))
	for _, id := range order {
		out = append(out, *seen[id])
	}
	return out
}
