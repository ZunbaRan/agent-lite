package project

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The business slot data of a project. The JSON shape is the one
// console_biz.json keeps per project (the shell's bizProjectData), so a
// project's data moves between the device file and the server's biz.json
// unchanged.

// BizPR is one pull request row of the product-dev panel.
type BizPR struct {
	ID        string `json:"id"`
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Branch    string `json:"branch"`
	Author    string `json:"author"`
	Status    string `json:"status"` // "open" | "review" | "merged"
	DiffStat  string `json:"diff_stat"`
	UpdatedAt string `json:"updated_at"`
}

// BizMilestone is one milestone of the client-delivery panel.
type BizMilestone struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Owner   string `json:"owner"`
	DueDate string `json:"due_date"`
	Status  string `json:"status"` // "todo" | "in_progress" | "done" | "blocked"
}

// BizDeliverable is one deliverable of the client-delivery panel.
type BizDeliverable struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Kind      string `json:"kind"`
	Status    string `json:"status"` // "draft" | "review" | "signed"
	UpdatedAt string `json:"updated_at"`
}

// BizKPI is one indicator of the growth panel.
type BizKPI struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value string `json:"value"`
	Delta string `json:"delta"`
}

// BizContent is one content row of the growth panel.
type BizContent struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Channel string `json:"channel"`
	Owner   string `json:"owner"`
	Status  string `json:"status"` // "idea" | "writing" | "published"
}

// BizProject is one project's business slot data.
type BizProject struct {
	DevPRs       []BizPR          `json:"dev_prs,omitempty"`
	Milestones   []BizMilestone   `json:"milestones,omitempty"`
	Deliverables []BizDeliverable `json:"deliverables,omitempty"`
	GrowthKPIs   []BizKPI         `json:"growth_kpis,omitempty"`
	ContentRows  []BizContent     `json:"content_rows,omitempty"`
	Seeded       bool             `json:"seeded,omitempty"`
}

// Business operations.
const (
	BizPRAdd             = "pr.add"
	BizPRCycle           = "pr.cycle"
	BizPRDelete          = "pr.delete"
	BizMilestoneAdd      = "milestone.add"
	BizMilestoneCycle    = "milestone.cycle"
	BizMilestoneDelete   = "milestone.delete"
	BizDeliverableAdd    = "deliverable.add"
	BizDeliverableCycle  = "deliverable.cycle"
	BizDeliverableDelete = "deliverable.delete"
	BizContentAdd        = "content.add"
	BizContentCycle      = "content.cycle"
	BizContentDelete     = "content.delete"
	BizKPIUpdate         = "kpi.update"
)

// BizArgs is the union of the arguments the operations take. Unused fields
// stay empty.
type BizArgs struct {
	Title   string `json:"title,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Author  string `json:"author,omitempty"`
	Owner   string `json:"owner,omitempty"`
	DueDate string `json:"due_date,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Channel string `json:"channel,omitempty"`
	Label   string `json:"label,omitempty"`
	Value   string `json:"value,omitempty"`
	Delta   string `json:"delta,omitempty"`
}

// NewBizOp builds an operation with a fresh idempotency key.
func NewBizOp(op, id, ifStatus string, args BizArgs) BizOp {
	raw, _ := json.Marshal(args)
	return BizOp{Key: newItemID("biz", time.Now()), Op: op, ID: id, If: ifStatus, Args: raw}
}

// ParseBiz decodes business slot data; empty input is an empty project.
func ParseBiz(data BizData) (BizProject, error) {
	var p BizProject
	if len(strings.TrimSpace(string(data))) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return BizProject{}, fmt.Errorf("%w: business data is not valid JSON: %v", ErrInvalid, err)
	}
	return p, nil
}

func nextStatus(cur string, order ...string) string {
	for i, s := range order {
		if s == cur && i+1 < len(order) {
			return order[i+1]
		}
	}
	return order[0]
}

// checkIf enforces the expected current status of a cycle operation. Two
// members cycling the same item: the second one's If no longer matches.
func checkIf(op BizOp, cur string) error {
	if op.If != "" && op.If != cur {
		// CurrentHash carries the item's current status.
		return &ConflictError{Path: "biz.json#" + op.ID, CurrentHash: cur}
	}
	return nil
}

// ApplyBizOpTo applies one operation to p. actorName is the caller's display
// name, the default Author and Owner of what they add. It returns the ID of
// the item the operation created or touched.
func ApplyBizOpTo(p *BizProject, op BizOp, actorName string, now time.Time) (string, error) {
	var args BizArgs
	if len(op.Args) > 0 {
		if err := json.Unmarshal(op.Args, &args); err != nil {
			return "", fmt.Errorf("%w: invalid arguments of %s: %v", ErrInvalid, op.Op, err)
		}
	}
	trim := strings.TrimSpace
	stamp := now.Format("01-02 15:04")
	or := func(v, def string) string {
		if v = trim(v); v == "" {
			return def
		}
		return v
	}
	missing := func() (string, error) {
		return "", fmt.Errorf("%w: %s %s", ErrNotFound, op.Op, op.ID)
	}
	needTitle := func() error {
		if trim(args.Title) == "" {
			return fmt.Errorf("%w: %s needs a title", ErrInvalid, op.Op)
		}
		return nil
	}

	switch op.Op {
	case BizPRAdd:
		if err := needTitle(); err != nil {
			return "", err
		}
		maxNum := 418
		for _, pr := range p.DevPRs {
			if pr.Number > maxNum {
				maxNum = pr.Number
			}
		}
		item := BizPR{
			ID: newItemID("pr", now), Number: maxNum + 1, Title: trim(args.Title),
			Branch: or(args.Branch, "feat/update"), Author: or(args.Author, actorName),
			Status: "open", DiffStat: "+0 / -0", UpdatedAt: stamp,
		}
		p.DevPRs = append([]BizPR{item}, p.DevPRs...)
		return item.ID, nil
	case BizPRCycle:
		for i := range p.DevPRs {
			if p.DevPRs[i].ID == op.ID {
				if err := checkIf(op, p.DevPRs[i].Status); err != nil {
					return "", err
				}
				p.DevPRs[i].Status = nextStatus(p.DevPRs[i].Status, "open", "review", "merged")
				p.DevPRs[i].UpdatedAt = stamp
				return op.ID, nil
			}
		}
		return missing()
	case BizPRDelete:
		for i := range p.DevPRs {
			if p.DevPRs[i].ID == op.ID {
				p.DevPRs = append(p.DevPRs[:i], p.DevPRs[i+1:]...)
				return op.ID, nil
			}
		}
		return missing()

	case BizMilestoneAdd:
		if err := needTitle(); err != nil {
			return "", err
		}
		item := BizMilestone{
			ID: newItemID("ms", now), Title: trim(args.Title), Owner: or(args.Owner, actorName),
			DueDate: or(args.DueDate, now.AddDate(0, 0, 7).Format("01-02")), Status: "todo",
		}
		p.Milestones = append(p.Milestones, item)
		return item.ID, nil
	case BizMilestoneCycle:
		for i := range p.Milestones {
			if p.Milestones[i].ID == op.ID {
				if err := checkIf(op, p.Milestones[i].Status); err != nil {
					return "", err
				}
				p.Milestones[i].Status = nextStatus(p.Milestones[i].Status, "todo", "in_progress", "done", "blocked")
				return op.ID, nil
			}
		}
		return missing()
	case BizMilestoneDelete:
		for i := range p.Milestones {
			if p.Milestones[i].ID == op.ID {
				p.Milestones = append(p.Milestones[:i], p.Milestones[i+1:]...)
				return op.ID, nil
			}
		}
		return missing()

	case BizDeliverableAdd:
		if err := needTitle(); err != nil {
			return "", err
		}
		item := BizDeliverable{
			ID: newItemID("dl", now), Title: trim(args.Title), Kind: or(args.Kind, "Doc"),
			Status: "draft", UpdatedAt: stamp,
		}
		p.Deliverables = append(p.Deliverables, item)
		return item.ID, nil
	case BizDeliverableCycle:
		for i := range p.Deliverables {
			if p.Deliverables[i].ID == op.ID {
				if err := checkIf(op, p.Deliverables[i].Status); err != nil {
					return "", err
				}
				p.Deliverables[i].Status = nextStatus(p.Deliverables[i].Status, "draft", "review", "signed")
				p.Deliverables[i].UpdatedAt = stamp
				return op.ID, nil
			}
		}
		return missing()
	case BizDeliverableDelete:
		for i := range p.Deliverables {
			if p.Deliverables[i].ID == op.ID {
				p.Deliverables = append(p.Deliverables[:i], p.Deliverables[i+1:]...)
				return op.ID, nil
			}
		}
		return missing()

	case BizContentAdd:
		if err := needTitle(); err != nil {
			return "", err
		}
		item := BizContent{
			ID: newItemID("cnt", now), Title: trim(args.Title), Channel: or(args.Channel, "WeChat"),
			Owner: or(args.Owner, actorName), Status: "idea",
		}
		p.ContentRows = append([]BizContent{item}, p.ContentRows...)
		return item.ID, nil
	case BizContentCycle:
		for i := range p.ContentRows {
			if p.ContentRows[i].ID == op.ID {
				if err := checkIf(op, p.ContentRows[i].Status); err != nil {
					return "", err
				}
				p.ContentRows[i].Status = nextStatus(p.ContentRows[i].Status, "idea", "writing", "published")
				return op.ID, nil
			}
		}
		return missing()
	case BizContentDelete:
		for i := range p.ContentRows {
			if p.ContentRows[i].ID == op.ID {
				p.ContentRows = append(p.ContentRows[:i], p.ContentRows[i+1:]...)
				return op.ID, nil
			}
		}
		return missing()

	case BizKPIUpdate:
		if trim(op.ID) == "" || trim(args.Value) == "" {
			return "", fmt.Errorf("%w: kpi.update needs an id and a value", ErrInvalid)
		}
		for i := range p.GrowthKPIs {
			if p.GrowthKPIs[i].ID == op.ID {
				p.GrowthKPIs[i].Value = trim(args.Value)
				if d := trim(args.Delta); d != "" {
					p.GrowthKPIs[i].Delta = d
				}
				return op.ID, nil
			}
		}
		// The indicators start as a device-side default; the first update of
		// one creates it on the server with the label the device shows.
		p.GrowthKPIs = append(p.GrowthKPIs, BizKPI{
			ID: trim(op.ID), Label: or(args.Label, trim(op.ID)), Value: trim(args.Value), Delta: trim(args.Delta),
		})
		return op.ID, nil
	}
	return "", fmt.Errorf("%w: unknown business operation %q", ErrInvalid, op.Op)
}
