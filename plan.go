package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

type Plan struct {
	Areas []Area `json:"areas"`
}

type Area struct {
	Focus string   `json:"focus"`
	IDs   []string `json:"ids"`
}

type investigation struct {
	focus string
	hunks []Hunk
}

// Apply the size guard only after related hunks have been brought together.
// A plan can use inclusive ranges to keep the response compact.
func partition(hunks []Hunk, plan Plan, limit int) ([]investigation, error) {
	if len(plan.Areas) == 0 || len(plan.Areas) > limit {
		return nil, fmt.Errorf("expected 1 to %d areas", limit)
	}
	pos := make(map[string]int, len(hunks))
	for i, h := range hunks {
		pos[h.ID] = i
	}
	seen := make([]bool, len(hunks))
	var jobs []investigation
	for _, a := range plan.Areas {
		if strings.TrimSpace(a.Focus) == "" || len(a.IDs) == 0 {
			return nil, errors.New("empty investigation")
		}
		var hs []Hunk
		for _, id := range a.IDs {
			l, r, ok := strings.Cut(id, "-")
			if !ok {
				r = l
			}
			start, ok1 := pos[l]
			end, ok2 := pos[r]
			if !ok1 || !ok2 || start > end {
				return nil, fmt.Errorf("invalid ID or range %s", id)
			}
			for i := start; i <= end; i++ {
				if seen[i] {
					return nil, fmt.Errorf("duplicate %s", hunks[i].ID)
				}
				seen[i] = true
				hs = append(hs, hunks[i])
			}
		}
		for _, batch := range batches(hs) {
			jobs = append(jobs, investigation{a.Focus, batch})
		}
	}
	for i, v := range seen {
		if !v {
			return nil, fmt.Errorf("missing %s", hunks[i].ID)
		}
	}
	return jobs, nil
}

func planWork(ctx context.Context, c Client, dir string, in Input) (jobs []investigation, err error) {
	count := len(batches(in.Hunks))
	if count == 1 {
		return []investigation{{"", in.Hunks}}, nil
	}
	step := begin(ctx, "plan", c.Name+" · "+quantity(len(in.Hunks), "hunk"))
	defer func() { step.end(err) }()
	limit := count * 2
	p := guide + "\n" + background(in) + fmt.Sprintf(`
Override the output format for planning. Read catalog.txt and inspect relevant changes. Divide the work by behavior or contract, keeping implementation, callers and tests together across files. Give each area a short focus and IDs. Include every ID from H1 through H%d exactly once. You may use inclusive ranges like H1-H7. Aim for %d areas, at most %d. Prefer up to 80 hunks per area. No review yet.`, len(in.Hunks), count, limit)
	for range maxAttempts {
		var plan Plan
		if err = c.infer(ctx, dir, step, p, &plan, err); err != nil {
			return nil, err
		}
		if jobs, err = partition(in.Hunks, plan, limit); err == nil {
			return jobs, nil
		}
		p += "\nRepair this plan (" + err.Error() + "):\n" + string(encode(plan))
	}
	return nil, fmt.Errorf("invalid investigation plan: %w", err)
}
