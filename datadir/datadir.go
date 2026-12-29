// Package datadir decides which directory a tool keeps its files in, and
// says why, the same way for the command line and for the plugin a
// gateway runs.
//
// There are two policies, and a tool picks one:
//
//   - A private store (Spec.PluginData true) is data the agent should reach
//     only through the plugin's tools: health figures, a food log. Its
//     config entry sets "private_data": true, the gateway hands the plugin
//     a directory in $CONDUIT_PLUGIN_DATA that the agent's file tools
//     refuse, and that directory wins over everything but --dir.
//   - One home (Spec.PluginData false) is a tool the owner also uses by
//     hand and wants one copy of: a journal, a sign-in. It never reads
//     $CONDUIT_PLUGIN_DATA, so the command line and the plugin use the
//     same files whenever they run as the same user.
//
// A household member's own instance (protocol.InstanceMember) is always
// private: both policies use $CONDUIT_PLUGIN_DATA then and nothing else can
// name another place, because every other place is the owner's.
//
// Otherwise the order is: the --dir flag, then (for a private store)
// $CONDUIT_PLUGIN_DATA, then the tool's own variable, then the default.
package datadir

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/jefflaplante/aegis-plugin-sdk/pathsreport"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// Spec says where a tool keeps its data directory.
type Spec struct {
	// Tool is the tool's name, and the plugin's: "fuel".
	Tool string
	// Env is the tool's own variable for the directory. Empty is the
	// tool's name in capitals and _DIR: FUEL_DIR.
	Env string
	// Default is the directory when nothing names another. Empty is
	// ~/.local/share/<tool>.
	Default string
	// PluginData makes $CONDUIT_PLUGIN_DATA decide, for a private store.
	PluginData bool
	// Flag is how the directory is named on the command line, for the
	// hints in the report. Empty is "--dir".
	Flag string
}

func (s Spec) env() string {
	if s.Env != "" {
		return s.Env
	}
	return strings.ToUpper(s.Tool) + "_DIR"
}

func (s Spec) flag() string {
	if s.Flag != "" {
		return s.Flag
	}
	return "--dir"
}

// DefaultDir is the directory when nothing names another.
//
// It is under the home directory and does not follow $XDG_DATA_HOME: the
// gateway passes a plugin HOME but not the XDG variables, so a default
// that followed them would put the command line's store and the plugin's
// in two places.
func (s Spec) DefaultDir() string {
	if s.Default != "" {
		return s.Default
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".", "."+s.Tool)
	}
	return filepath.Join(home, ".local", "share", s.Tool)
}

// Resolve returns the data directory and what chose it. flagValue is the
// --dir flag, empty when it was not given.
func (s Spec) Resolve(flagValue string) (dir, source string) {
	if m := protocol.InstanceMember(); m != "" {
		if d := os.Getenv(protocol.EnvDataDir); d != "" {
			return d, "$" + protocol.EnvDataDir + " (a household member's own instance)"
		}
		// Never the owner's files: a place that cannot exist.
		return filepath.Join(os.DevNull, s.Tool), "no $" + protocol.EnvDataDir + " for a household member's instance"
	}
	if flagValue != "" {
		return flagValue, s.flag()
	}
	if s.PluginData {
		if d := os.Getenv(protocol.EnvDataDir); d != "" {
			return d, "$" + protocol.EnvDataDir + " (set by the Conduit gateway)"
		}
	}
	if d := os.Getenv(s.env()); d != "" {
		return d, "$" + s.env()
	}
	consulted := []string{s.flag()}
	if s.PluginData {
		consulted = append(consulted, "$"+protocol.EnvDataDir)
	}
	consulted = append(consulted, "$"+s.env())
	return s.DefaultDir(), "default (no " + join(consulted) + ")"
}

// join writes "a, b or c".
func join(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " or " + parts[len(parts)-1]
}

// Report starts the `paths` report of a tool with one data directory:
// the directory and what chose it, the variables consulted, and any second
// store on this machine. markers are the files that make a directory a
// store of this tool (its database, its config file): another candidate
// directory holding one is reported, with a warning. The tool then adds
// its own files with Report.Add.
//
// It opens, locks and creates nothing.
func (s Spec) Report(flagValue, version string, markers ...string) *pathsreport.Report {
	r := pathsreport.New(s.Tool, version)
	dir, source := s.Resolve(flagValue)
	r.Add("data directory", dir, source)
	if s.PluginData {
		r.AddEnv(protocol.EnvDataDir, s.env(), protocol.EnvGatewayDataDir)
	} else {
		r.AddEnv(s.env(), protocol.EnvDataDir, protocol.EnvGatewayDataDir)
	}

	switch {
	case s.PluginData && r.AsPlugin() && os.Getenv(protocol.EnvDataDir) == "":
		r.Warn("The gateway gave this plugin no data directory ($%s is not set): its config entry lacks \"private_data\": true, so the store is at %s.",
			protocol.EnvDataDir, dir)
	case !s.PluginData && !r.AsPlugin():
		r.Note("%[1]s does not read $%[2]s: the Conduit plugin uses the %[3]s in its config entry's env, else the default of the user the gateway runs as. `conduit plugins call %[1]s paths` shows the plugin's own answer.",
			s.Tool, protocol.EnvDataDir, s.env())
	case s.PluginData && !r.AsPlugin() && flagValue == "" && os.Getenv(s.env()) == "":
		r.Note("This is the shared default location, not the gateway's private store: a run under Conduit uses $%s instead, and a store written here becomes a second store. For hand runs, set %s or $%s.",
			protocol.EnvDataDir, s.flag(), s.env())
	}

	cands := []pathsreport.Candidate{{Path: s.DefaultDir(), Why: "default location"}}
	if d := os.Getenv(s.env()); d != "" {
		cands = append(cands, pathsreport.Candidate{Path: d, Why: "$" + s.env()})
	}
	cands = append(cands, pathsreport.ConduitCandidates(s.Tool)...)
	r.AddOthers(dir, cands, markers, func(p string) string {
		return s.Tool + " " + s.flag() + " " + p + " <command>, or set " + s.env() + "=" + p
	})
	return r
}
