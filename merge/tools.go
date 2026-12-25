package merge

import (
	"fmt"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/schema"
)

// ToolNames are the tools Tools makes, for a gateway's device_tools list.
var ToolNames = []string{"merge_state", "merge_export", "merge_stage", "merge_plan", "merge_apply", "merge_settle", "merge_undo", "merge_cancel", "merge_receipts"}

// Tools are the merge's tools, for the owner's devices and the command
// line only: never the agent, a tap or the timer. merger is called when a
// tool runs, once the plugin's store is open. changes names the views a
// merge may change.
func Tools(merger func() *Merger, changes []string) []plugin.Tool {
	mergeID := schema.String("The merge's id: made by the device, new for each merge, 8 to 64 characters.")
	attempt := schema.String("A name for this one try, new for each call that is sent: 8 to 64 characters. merge_cancel takes it when no answer came.")
	choices := schema.AnyObject("The owner's answers: {plan: store_id, settings: {key: store_id}, kinds: {kind: store_id or \"both\"}, items: {id: store_id or \"both\"}, alike: {kind: store_id}}. items also answers a pair that looks the same (alike in a plan), and alike all of a kind: the store whose version stands for the two.")
	source := schema.String("What to call the source in the name of a record kept in both versions, like iPhone.")
	closed := schema.Strings("Groups of records and rows that are switched off on the device this store is kept on (sleep): not taken, and counted, like those switched off in the store. The same in merge_state, merge_plan and merge_apply. What is here of them already stays.")
	shut := func(groups []string) *Merger {
		m := merger()
		m.Shut = groups
		return m
	}
	from := schema.Integer("Where the page of items starts. Default 0.")
	tool := func(name, effect, desc string, input map[string]any, run plugin.Handler) plugin.Tool {
		t := plugin.Tool{Name: name, Effect: effect, Description: desc + " For the owner's devices, not the agent.",
			Input: input, Origins: plugin.Uploaders, Run: run}
		if effect == plugin.Write {
			t.Changes = changes
		}
		return t
	}
	return []plugin.Tool{
		tool("merge_state", plugin.Read, "This store's id, and what another store must know of it to be exported for it.",
			schema.Object(map[string]any{"closed": closed}),
			func(c *plugin.Call) (*plugin.Result, error) {
				var a struct {
					Closed []string `json:"closed"`
				}
				if err := c.Decode(&a); err != nil {
					return nil, err
				}
				s, err := shut(a.Closed).State()
				if err != nil {
					return nil, err
				}
				return plugin.OK("The store's state.", s), nil
			}),
		tool("merge_export", plugin.Read, "One page of everything this store holds, for merging it into another store.",
			schema.Object(map[string]any{
				"peer":   schema.String("The store_id of the store it goes to."),
				"state":  schema.String("That store's state, as its merge_state gave it."),
				"page":   schema.Integer("The page, from 1; 0 is the header alone, read afresh."),
				"digest": schema.String("The digest of the first page's header. Leave out for the first."),
			}, "peer"),
			func(c *plugin.Call) (*plugin.Result, error) {
				var a struct {
					Peer   string `json:"peer"`
					State  string `json:"state"`
					Page   int    `json:"page"`
					Digest string `json:"digest"`
				}
				if err := c.Decode(&a); err != nil {
					return nil, err
				}
				p, err := merger().Export(a.Peer, a.State, a.Page, a.Digest)
				if err != nil {
					return nil, err
				}
				return plugin.OK(fmt.Sprintf("Page %d of %d.", p.Page, p.Pages), p), nil
			}),
		tool("merge_stage", plugin.Write, "Keep one page of another store's export for a merge. Changes no record.",
			schema.Object(map[string]any{
				"merge":  mergeID,
				"header": schema.AnyObject("The export's header, as it came."),
				"page":   schema.Integer("The page, from 1."),
				"pages":  schema.Integer("How many there are."),
				"sha256": schema.String("The page's sha256, as it came."),
				"data":   schema.String("The page's data, as it came."),
			}, "merge", "header", "page", "pages", "sha256", "data"),
			func(c *plugin.Call) (*plugin.Result, error) {
				var a struct {
					Merge string `json:"merge"`
					Page
				}
				if err := c.Decode(&a); err != nil {
					return nil, err
				}
				have, err := merger().Stage(a.Merge, &a.Page)
				if err != nil {
					return nil, err
				}
				return unchanged(fmt.Sprintf("%d of %d pages are here.", have, a.Pages), map[string]int{"have": have, "pages": a.Pages}), nil
			}),
		tool("merge_plan", plugin.Write, "What merging the staged source would do, with the conflicts to answer. It runs the merge and takes it back: no record changes.",
			schema.Object(map[string]any{"merge": mergeID, "choices": choices, "source_name": source, "from": from, "closed": closed,
				"plan_token": schema.String("With from: the plan_token of the plan this is a further page of. It is then read, not made again, while it is kept."),
			}, "merge"),
			func(c *plugin.Call) (*plugin.Result, error) {
				var a struct {
					Merge   string   `json:"merge"`
					Choices Choices  `json:"choices"`
					Name    string   `json:"source_name"`
					From    int      `json:"from"`
					Token   string   `json:"plan_token"`
					Closed  []string `json:"closed"`
				}
				if err := c.Decode(&a); err != nil {
					return nil, err
				}
				var r *Report
				var err error
				if a.From > 0 && a.Token != "" {
					r, err = shut(a.Closed).PlanPage(a.Merge, a.Token, a.From)
				}
				if r == nil && err == nil {
					r, err = shut(a.Closed).Plan(a.Merge, a.Choices, a.Name, a.From)
				}
				if err != nil {
					return nil, err
				}
				return unchanged(fmt.Sprintf("%d changes, %d conflicts, %d to answer.", r.Changes, r.Conflicts, r.Unanswered), r), nil
			}),
		tool("merge_apply", plugin.Write, "Merge as planned, after a backup. Refused when either store or the choices changed since the plan. The same merge again answers with its receipt.",
			schema.Object(map[string]any{"merge": mergeID, "attempt": attempt, "choices": choices, "source_name": source, "closed": closed,
				"plan_token":    schema.String("The plan's plan_token."),
				"source_digest": schema.String("The source's digest, read again just now (merge_export with page 0)."),
			}, "merge", "plan_token", "source_digest"),
			func(c *plugin.Call) (*plugin.Result, error) {
				var a struct {
					Merge   string   `json:"merge"`
					Choices Choices  `json:"choices"`
					Name    string   `json:"source_name"`
					Attempt string   `json:"attempt"`
					Token   string   `json:"plan_token"`
					Digest  string   `json:"source_digest"`
					Closed  []string `json:"closed"`
				}
				if err := c.Decode(&a); err != nil {
					return nil, err
				}
				r, err := shut(a.Closed).ApplyAttempt(a.Merge, a.Attempt, a.Choices, a.Name, a.Token, a.Digest)
				if err != nil {
					return nil, err
				}
				return plugin.OK(fmt.Sprintf("Merged: %d changes.", r.Changes), r.Brief()), nil
			}),
		tool("merge_settle", plugin.Write, "Note in the source's log that it was merged into another store. Changes no record.",
			schema.Object(map[string]any{"receipt": schema.AnyObject("The answer of merge_apply.")}, "receipt"),
			func(c *plugin.Call) (*plugin.Result, error) {
				var a struct {
					Receipt Report `json:"receipt"`
				}
				if err := c.Decode(&a); err != nil {
					return nil, err
				}
				if err := merger().Settle(&a.Receipt); err != nil {
					return nil, err
				}
				return unchanged("Noted.", nil), nil
			}),
		tool("merge_undo", plugin.Write, "Take back the newest merge into this store. Refused when what it wrote was changed or used since.",
			schema.Object(map[string]any{"merge": mergeID, "attempt": attempt}, "merge"),
			func(c *plugin.Call) (*plugin.Result, error) {
				var a struct {
					Merge   string `json:"merge"`
					Attempt string `json:"attempt"`
				}
				if err := c.Decode(&a); err != nil {
					return nil, err
				}
				r, err := merger().UndoAttempt(a.Merge, a.Attempt)
				if err != nil {
					return nil, err
				}
				return plugin.OK("The merge is undone.", r.Brief()), nil
			}),
		tool("merge_cancel", plugin.Write, "After a merge_apply or merge_undo that got no answer: refuses that try from now on, should it still arrive, and answers with the merge's receipt, or none when it was not made. Changes no record.",
			schema.Object(map[string]any{"merge": mergeID, "from": from,
				"attempt": schema.String("The attempt that was sent. Without one nothing is cancelled."),
			}, "merge"),
			func(c *plugin.Call) (*plugin.Result, error) {
				var a struct {
					Merge   string `json:"merge"`
					Attempt string `json:"attempt"`
					From    int    `json:"from"`
				}
				if err := c.Decode(&a); err != nil {
					return nil, err
				}
				r, err := merger().Cancel(a.Merge, a.Attempt, a.From)
				if err != nil {
					return nil, err
				}
				rs := []*Report{}
				if r != nil {
					rs = append(rs, r.Brief())
				}
				return unchanged(fmt.Sprintf("%d merges.", len(rs)), map[string]any{"receipts": rs}), nil
			}),
		tool("merge_receipts", plugin.Read, "The merges this store took part in, newest first; with merge, that one with its records.",
			schema.Object(map[string]any{"merge": schema.String("One merge's id."), "from": from}),
			func(c *plugin.Call) (*plugin.Result, error) {
				var a struct {
					Merge string `json:"merge"`
					From  int    `json:"from"`
				}
				if err := c.Decode(&a); err != nil {
					return nil, err
				}
				rs, err := merger().Receipts(a.Merge, a.From)
				if err != nil {
					return nil, err
				}
				for i := range rs {
					rs[i] = rs[i].Brief()
				}
				return plugin.OK(fmt.Sprintf("%d merges.", len(rs)), map[string]any{"receipts": rs}), nil
			}),
	}
}

// unchanged is a success that redraws no view.
func unchanged(content string, data any) *plugin.Result {
	r := plugin.OK(content, data)
	r.Changed = []string{}
	return r
}
