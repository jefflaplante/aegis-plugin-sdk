# aegis-plugin-sdk

The Go module every Conduit plugin shares: the plugin protocol's types, the
`manifest` / `call` / `view` dispatcher, scene builders and checks, the data
directory and `paths` report, a file lock and test helpers.

A Conduit plugin is an executable the gateway runs once per request:

```text
<bin> conduit manifest          # what the plugin offers
<bin> conduit call <tool>       # run a tool; the request is JSON on stdin
<bin> conduit view <name>       # draw a tile or a sheet as a scene
```

The SDK has no dependency outside the standard library.

## A plugin

```go
p := &plugin.Plugin{
    Name: "acme", Version: version, Description: "Acme task list.",
    Tools: []plugin.Tool{{
        Name: "add", Description: "Add a task.",
        Input:  schema.Object(map[string]any{"text": schema.String("What to do.")}, "text"),
        Effect: plugin.Write, Changes: []string{"today"},
        Run: func(c *plugin.Call) (*plugin.Result, error) {
            var in struct{ Text string `json:"text"` }
            if err := c.Decode(&in); err != nil {
                return nil, err
            }
            // ...
            return plugin.OK("Added.", nil), nil
        },
    }},
    Views: []plugin.View{{
        Name: "today", Title: "Acme", Description: "Open tasks.",
        Draw: func(v *plugin.ViewCall) (any, error) {
            return scene.VStack(8, scene.Headline("3", "open")), nil
        },
    }},
}
// in the program's `conduit` command:
if err := p.Main(args, os.Stdin, os.Stdout); err != nil {
    fmt.Fprintln(os.Stderr, err)
    os.Exit(1)
}
```

[example/acme](example/acme) is a complete plugin, with tests.

## Packages

| Package | What it holds |
| --- | --- |
| `protocol` | The wire types and constants: manifest, call and view requests and results, origins, capabilities, the gateway's bounds, and the manifest validation the gateway applies. |
| `plugin` | A plugin described as data, and `Main` to serve it: origin rules, strict argument decoding, tool failure against protocol failure, the default `changed`, the fallback for older gateways, the `paths` tool. `View.Personal` keeps a view from ever being shared with the household; `SignIn` names the tool behind `/plugins signin`. |
| `series` | The `metrics` and `series` tools every plugin with figures over time offers the same way, with the bounds on a question. |
| `schema` | Short builders for a tool's JSON Schema. |
| `scene` | Builders for scene nodes, `Plain` (the rewrite for a gateway without `surface.rich.v1`) and `Check` (a pre-flight for a scene against the manifest). |
| `datadir` | Which directory a tool keeps its files in, and why: `--dir`, `$CONDUIT_PLUGIN_DATA`, the tool's own variable, the default. In a household member's own instance (`CONDUIT_PLUGIN_MEMBER`) always `$CONDUIT_PLUGIN_DATA`. |
| `pathsreport` | The report behind every plugin's `paths` tool. |
| `merge` | Brings one store's records into another when the owner asks, in either direction: a plan to look at first, the owner's answers, a backup, and undo. A plugin says what its records are; the package has no dependencies, and its tests are the nested module `merge/mergetest`. |
| `lock` | A bounded `flock` around a read-change-write. |
| `plugintest` | A stand-in gateway that runs the built binary as Conduit does, scene checks for every kind of gateway, and golden files. |

## What the SDK decides

So that plugins do not drift again, these are the same everywhere:

- **Who may call a tool.** `Tool.Origins` lists the origins (`agent`, `tap`,
  `cli`, `device`, `timer`, `plugin`); empty is anyone. The list goes out in the
  manifest, so a current gateway refuses another origin before the plugin
  runs; the plugin checks again, for older gateways. A call with no origin is
  the command line; an origin the protocol does not have is refused, and so is
  a manifest that names one. The origin is the gateway's word, not a security
  boundary between two programs of one user.
- **Whether anyone is there.** `Call.Attended()` takes the gateway's
  `attended` mark when it sends one, and otherwise decides from the origin
  and the agent turn's `interactive` mark.
- **Structured results for the model.** `Tool.DataInMessage` asks the gateway
  to show the model the call's `data` beside its text, for a tool whose answer
  lives in the data (a search's hits). The text is still what a person reads.
- **Arguments are decoded strictly.** An argument the tool does not have is an
  error the caller is told about.
- **Tool failure or protocol failure.** `plugin.Failf` and errors made with
  `plugin.Refuse` are `{"ok": false}` with exit status 0. Any other error is a
  non-zero exit. A device retries the second kind and not the first.
- **Reading another plugin.** A tool or a view lists `Needs`: reads of other
  plugins' tools that the gateway makes before it runs yours, if the owner
  consented to them (`reads` in the config entry). `Call.Peer` and
  `ViewCall.Peer` give each answer, or a code; a read that failed leaves its
  part out and never fails the call. A tool answers other plugins only with
  `Share: true`, which only a read tool may have.
- **What the owner keeps from the agent.** `AgentGate` runs for the agent's
  calls and for a plugin's read that is made for one (`Call.ForAgent`), so a
  switch that is off cannot be got around through another plugin.
- **Figures over time.** `series.Source` makes the `metrics` and `series`
  tools: ids, local dates, at most 400 days, a missing day absent and never
  zero, a week as the mean, the sum or the last of its days.
- **What a write redraws.** A successful write that names no view redraws the
  views its tool declares in `Changes`. Return an empty, non-nil `Changed` to
  redraw nothing.
- **Older gateways.** A view is drawn once, in full. The SDK rewrites it when
  the gateway does not list `surface.rich.v1`, takes out what opens a sheet
  when it does not list `surface.sheet.v1`, and leaves out row bars, stacked
  bars and limit lines when it does not list `surface.bars.v1`. A form's long
  text, mail address field and button name (`scene.Form`, `LongField`,
  `EmailField`) become lines of text when it does not list `surface.forms.v1`.
- **Long text from a tap.** The agent's call that the owner approved comes as
  a tap too, and its card shows only the first 1500 characters. A tool that
  takes long text checks `Call.Context.OwnHand()` and refuses more than that
  when it is false.
- **`paths`.** Set `Plugin.Paths` and every plugin answers the same question
  the same way, without opening its store.

## Testing a plugin

```go
func TestScenes(t *testing.T) {
    p := acme.New(t.TempDir(), clock)
    plugintest.CheckPlugin(t, p)   // manifest, and every tile for every kind of gateway
    plugintest.Golden(t, "today", plugintest.Draw(t, p, "today", nil, plugin.AllCapabilities...))
}

func TestThroughGateway(t *testing.T) {
    g := &plugintest.Gateway{Path: plugintest.Build(t, "./cmd/acme"), Name: "acme", DataDir: t.TempDir()}
    g.Version(t, acme.Version)     // a stale build fails here, not later
    res, err := g.Agent("add", map[string]any{"text": "Order anvils"}, true)
    // ...
}
```

`UPDATE_GOLDEN=1 go test ./...` writes the golden files. Keep what they show
invented and fixed.

`plugintest.CheckSeries(t, p)` checks the two series tools against the
convention. `Gateway.Peers` and `plugintest.DrawWith` answer a plugin's
needs, and `Gateway.Shared` calls a tool as another plugin's read.

A manifest that names the origin `plugin`, as every shared tool with a list
of origins does, needs a gateway with peer reads: an older one refuses the
manifest. Upgrade the gateway first.

## Development

```bash
make ci   # build, gofmt, vet, staticcheck and the race tests, as CI runs them
```

## Licence

[PolyForm Noncommercial 1.0.0](LICENSE).
