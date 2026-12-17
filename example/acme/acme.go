// Package acme is a small plugin written with the SDK: a task list kept in
// one JSON file. It is what the SDK's own tests run, and the shortest
// complete answer to "what does a plugin look like".
package acme

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/datadir"
	"github.com/jefflaplante/aegis-plugin-sdk/lock"
	"github.com/jefflaplante/aegis-plugin-sdk/pathsreport"
	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/scene"
	"github.com/jefflaplante/aegis-plugin-sdk/schema"
)

// Version is the plugin's version.
const Version = "0.1.0"

// Dirs says where acme keeps its file: a private store, so the gateway's
// $CONDUIT_PLUGIN_DATA decides when the config entry asks for one.
var Dirs = datadir.Spec{Tool: "acme", PluginData: true}

const fileName = "tasks.json"

// Task is one thing to do.
type Task struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Done  bool   `json:"done"`
	Added string `json:"added"`
}

type store struct {
	dir   string
	Tasks []Task `json:"tasks"`
	Next  int    `json:"next"`
	// Sweeps counts the timer's runs.
	Sweeps int `json:"sweeps"`
}

func load(dir string) (*store, error) {
	s := &store{dir: dir, Next: 1}
	data, err := os.ReadFile(filepath.Join(dir, fileName))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("%s: %w", fileName, err)
	}
	return s, nil
}

func (s *store) save() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, fileName+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, fileName))
}

// change runs one read-change-write under the directory's lock.
func change(dir string, fn func(s *store) error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, err := lock.Acquire(filepath.Join(dir, "lock"), 0)
	if errors.Is(err, lock.ErrBusy) {
		return plugin.Refuse("acme is busy: another acme is still writing. Try again.")
	}
	if err != nil {
		return err
	}
	defer unlock()
	s, err := load(dir)
	if err != nil {
		return err
	}
	if err := fn(s); err != nil {
		return err
	}
	return s.save()
}

func (s *store) open() []Task {
	var out []Task
	for _, t := range s.Tasks {
		if !t.Done {
			out = append(out, t)
		}
	}
	return out
}

// New describes the plugin. dir is the --dir flag, empty when not given;
// now is the clock, so a test can hold it still.
func New(dir string, now func() time.Time) *plugin.Plugin {
	dir, _ = Dirs.Resolve(dir)
	return &plugin.Plugin{
		Name:        "acme",
		Version:     Version,
		Description: "Acme task list: add tasks, tick them off, see what is open.",
		Guide: "Use acme_add when the owner asks to remember something to do, acme_list to see what is open, " +
			"acme_complete with a task's id (t1, t2, …) when they say it is done. acme_clear is the owner's own.",
		TurnsMarked: plugin.TurnsMarkedFromEnv("ACME_INTERACTIVE"),
		Paths: func() *pathsreport.Report {
			r := Dirs.Report(dir, Version, fileName)
			r.Add("tasks", filepath.Join(dir, fileName), "in the data directory")
			return r
		},
		Tools: []plugin.Tool{
			{
				Name: "add", Description: "Add a task to the list.",
				Input:  schema.Object(map[string]any{"text": schema.String("What to do, one line.")}, "text"),
				Effect: plugin.Write, Changes: []string{"today"}, Arg: "text",
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					var in struct {
						Text string `json:"text"`
					}
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					in.Text = strings.TrimSpace(in.Text)
					if in.Text == "" {
						return plugin.Failf("text is empty: say what to do"), nil
					}
					var added Task
					err := change(dir, func(s *store) error {
						added = Task{ID: fmt.Sprintf("t%d", s.Next), Text: in.Text, Added: now().UTC().Format(time.RFC3339)}
						s.Next++
						s.Tasks = append(s.Tasks, added)
						return nil
					})
					if err != nil {
						return nil, err
					}
					// No `changed`: the SDK names the views the tool declares.
					return plugin.OK(fmt.Sprintf("Added %s: %s", added.ID, added.Text), added), nil
				},
			},
			{
				Name: "complete", Description: "Mark a task done by its id.",
				Input:  schema.Object(map[string]any{"id": schema.String("The task's id, such as t3.")}, "id"),
				Effect: plugin.Write, Changes: []string{"today"}, Arg: "id",
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					var in struct {
						ID string `json:"id"`
					}
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					var text string
					err := change(dir, func(s *store) error {
						for i := range s.Tasks {
							if s.Tasks[i].ID == in.ID && !s.Tasks[i].Done {
								s.Tasks[i].Done, text = true, s.Tasks[i].Text
								return nil
							}
						}
						return plugin.Refuse("no open task %q", in.ID)
					})
					if err != nil {
						return nil, err
					}
					return plugin.OK("Done: "+text, map[string]any{"id": in.ID}), nil
				},
			},
			{
				Name: "list", Description: "The open tasks, oldest first.", Effect: plugin.Read,
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					if err := c.Decode(&struct{}{}); err != nil {
						return nil, err
					}
					s, err := load(dir)
					if err != nil {
						return nil, err
					}
					open := s.open()
					lines := make([]string, 0, len(open))
					for _, t := range open {
						lines = append(lines, "- "+t.ID+": "+t.Text)
					}
					if len(lines) == 0 {
						lines = []string{"Nothing is open."}
					}
					return plugin.OK(strings.Join(lines, "\n"), map[string]any{"tasks": open}), nil
				},
			},
			{
				Name: "clear", Description: "Remove every finished task. The owner's own: not for the agent.",
				Effect: plugin.Write, Changes: []string{"today"}, Origins: plugin.OwnerOnly,
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					removed := 0
					err := change(dir, func(s *store) error {
						kept := s.Tasks[:0]
						for _, t := range s.Tasks {
							if t.Done {
								removed++
							} else {
								kept = append(kept, t)
							}
						}
						s.Tasks = kept
						return nil
					})
					if err != nil {
						return nil, err
					}
					if removed == 0 {
						// Nothing changed, so nothing is redrawn.
						res := plugin.OK("Nothing to clear.", nil)
						res.Changed = []string{}
						return res, nil
					}
					return plugin.OK(fmt.Sprintf("Cleared %d finished.", removed), map[string]any{"removed": removed}), nil
				},
			},
			{
				Name: "sweep", Description: "The timer's run: counts itself and asks to run again in an hour.",
				Effect: plugin.Write, Origins: plugin.TimerOnly,
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					var n int
					if err := change(dir, func(s *store) error { s.Sweeps++; n = s.Sweeps; return nil }); err != nil {
						return nil, err
					}
					res := plugin.OK(fmt.Sprintf("Sweep %d.", n), nil)
					res.Changed = []string{}
					res.NextTickSeconds = 3600
					return res, nil
				},
			},
		},
		Views: []plugin.View{
			{
				Name: "today", Title: "Acme", Description: "The open tasks, with a line to add one.", Span: 2,
				Draw: func(v *plugin.ViewCall) (any, error) {
					s, err := load(dir)
					if err != nil {
						return nil, err
					}
					open := s.open()
					v.Detail = fmt.Sprintf("%d open", len(open))
					items := make([]scene.Node, 0, len(open))
					for _, t := range open {
						items = append(items, scene.With(scene.Item(t.ID, t.Text), "ref", t.ID,
							"sheet", scene.Sheet("task", map[string]any{"id": t.ID})))
					}
					list := scene.With(scene.List("open", items...),
						"actions", []scene.Node{
							scene.RowAction("done", "Done", "check", "ok", "remove", "complete", map[string]any{"id": "{{item.ref}}"}),
						},
						"leading", []string{"done"},
						"compose", scene.Compose("Add a task", "add", map[string]any{"text": "{{input.text}}"}))
					return scene.VStack(8,
						scene.Figures(
							scene.Figure("Open", fmt.Sprint(len(open)), "", ""),
							scene.Figure("Done", fmt.Sprint(len(s.Tasks)-len(open)), "", "")),
						scene.Chip(fmt.Sprintf("%d sweeps", s.Sweeps), "info"),
						list,
					), nil
				},
			},
			{
				Name: "task", Title: "Task", Description: "One task, opened from its row.", Sheet: true,
				Draw: func(v *plugin.ViewCall) (any, error) {
					var in struct {
						ID string `json:"id"`
					}
					if err := v.Decode(&in); err != nil {
						return nil, err
					}
					s, err := load(dir)
					if err != nil {
						return nil, err
					}
					for _, t := range s.Tasks {
						if t.ID != in.ID {
							continue
						}
						v.Title = t.Text
						state := "Open"
						if t.Done {
							state = "Done"
						}
						return scene.VStack(8,
							scene.Metric("State", state, "", ""),
							scene.Caption("Added "+t.Added),
						), nil
					}
					// What the row named is gone: say so, do not fail.
					return scene.Note("That task is no longer on the list."), nil
				},
			},
		},
	}
}
