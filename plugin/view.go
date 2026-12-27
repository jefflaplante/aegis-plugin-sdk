package plugin

import (
	"encoding/json"
	"fmt"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"github.com/jefflaplante/aegis-plugin-sdk/scene"
)

// ViewCall is one drawing of a view.
type ViewCall struct {
	Plugin *Plugin
	View   *View
	// Args are the arguments of the row or button that opened a sheet
	// view. A tile has none.
	Args map[string]any
	// Supports is what the gateway said it can do with the scene.
	Supports []string
	// Peers are the answers to the view's Needs. Use Peer.
	Peers map[string]protocol.Peer
	// Title starts as the view's title; a draw may set another.
	Title string
	// Detail is the short line at the right of the tile's header, at most
	// 40 characters; a draw sets it. It is dropped for a gateway without
	// the rich additions.
	Detail string
	// Span and Column start as the view's; a draw may set others.
	Span, Column int
}

// Peer is the answer to the need called as. A gateway that sent none reads
// as protocol.PeerNotFound: leave that part of the scene out, with a note.
func (v *ViewCall) Peer(as string) protocol.Peer { return peer(v.Peers, as) }

// Has reports whether the gateway listed a capability.
func (v *ViewCall) Has(capability string) bool {
	return protocol.ViewRequest{Supports: v.Supports}.Has(capability)
}

// Sheets reports whether the gateway opens sheets: rows may carry `sheet`
// and `input_text`. Without it nothing would open them.
func (v *ViewCall) Sheets() bool { return v.Has(protocol.CapSheet) }

// Rich reports whether the gateway takes the rich scene additions. A draw
// need not ask: a scene drawn in full is rewritten for a gateway without
// them. It is for a view that would rather lay the plain scene out itself.
func (v *ViewCall) Rich() bool { return v.Has(protocol.CapRich) }

// Decode reads a sheet view's arguments into a struct, strictly. The error
// is a Refusal. A view that takes arguments should draw a short note, not
// fail, when what they name is gone.
func (v *ViewCall) Decode(into any) error {
	if len(v.Args) == 0 {
		return Decode(nil, into)
	}
	raw, err := json.Marshal(v.Args)
	if err != nil {
		return err
	}
	return Decode(raw, into)
}

// View draws the view a request names. An error return is a protocol
// failure.
func (p *Plugin) View(req protocol.ViewRequest) (*protocol.ViewResult, error) {
	v := p.view(req.View)
	if v == nil {
		return &protocol.ViewResult{OK: false, Error: fmt.Sprintf("%s has no view named %q (one of: %s)",
			p.Name, req.View, names(p.Views, func(v View) string { return v.Name }))}, nil
	}
	vc := &ViewCall{Plugin: p, View: v, Args: req.Args, Supports: req.Supports, Peers: req.Peers,
		Title: v.Title, Span: v.Span, Column: v.Column}
	root, err := v.Draw(vc)
	if err != nil {
		if reason, ok := p.refusal(err); ok {
			return &protocol.ViewResult{OK: false, Error: reason}, nil
		}
		return nil, err
	}
	if root == nil {
		return nil, fmt.Errorf("view %s drew nothing: a view with nothing to show draws a sentence", v.Name)
	}
	res := &protocol.ViewResult{OK: true, Title: vc.Title, Root: root, Span: vc.Span, Column: vc.Column, Detail: vc.Detail}
	if !req.Has(protocol.CapRich) {
		// A gateway that does not list the rich additions refuses a scene
		// that has them.
		if res.Root, err = scene.Plain(root, req.Has(protocol.CapSheet)); err != nil {
			return nil, fmt.Errorf("view %s: %w", v.Name, err)
		}
		res.Detail = ""
	} else if !req.Has(protocol.CapSheet) {
		if res.Root, err = scene.NoSheets(root); err != nil {
			return nil, fmt.Errorf("view %s: %w", v.Name, err)
		}
	}
	if !req.Has(protocol.CapBars) {
		if res.Root, err = scene.NoBars(res.Root); err != nil {
			return nil, fmt.Errorf("view %s: %w", v.Name, err)
		}
	}
	if !req.Has(protocol.CapForms) {
		if res.Root, err = scene.NoLongForms(res.Root); err != nil {
			return nil, fmt.Errorf("view %s: %w", v.Name, err)
		}
	}
	return res, nil
}

// AllCapabilities is what a view run by hand at a terminal is drawn for:
// the scene in full.
var AllCapabilities = []string{protocol.CapSheet, protocol.CapRich, protocol.CapBars, protocol.CapForms}
