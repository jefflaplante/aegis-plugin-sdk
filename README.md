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
| `plugin` | A plugin described as data, and `Main` to serve it: origin rules, strict argument decoding, tool failure against protocol failure, the default `changed`, the fallback for older gateways, the `paths` tool. |
| `schema` | Short builders for a tool's JSON Schema. |
| `scene` | Builders for scene nodes, `Plain` (the rewrite for a gateway without `surface.rich.v1`) and `Check` (a pre-flight for a scene against the manifest). |
| `datadir` | Which directory a tool keeps its files in, and why: `--dir`, `$CONDUIT_PLUGIN_DATA`, the tool's own variable, the default. |
| `pathsreport` | The report behind every plugin's `paths` tool. |
| `lock` | A bounded `flock` around a read-change-write. |
| `plugintest` | A stand-in gateway that runs the built binary as Conduit does, scene checks for every kind of gateway, and golden files. |

## What the SDK decides

So that plugins do not drift again, these are the same everywhere:

- **Who may call a tool.** `Tool.Origins` lists the origins (`agent`, `tap`,
  `cli`, `device`, `timer`); empty is anyone. The list goes out in the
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
- **What a write redraws.** A successful write that names no view redraws the
  views its tool declares in `Changes`. Return an empty, non-nil `Changed` to
  redraw nothing.
- **Older gateways.** A view is drawn once, in full. The SDK rewrites it when
  the gateway does not list `surface.rich.v1`, and takes out what opens a sheet
  when it does not list `surface.sheet.v1`.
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

## Development

```bash
make ci   # build, gofmt, vet, staticcheck and the race tests, as CI runs them
```

## Licence

[PolyForm Noncommercial 1.0.0](LICENSE).
