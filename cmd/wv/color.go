package main

import (
	"fmt"
	"io"
	"os"
	"regexp"

	"github.com/mparrett/weft/internal/weave"
)

// Colour is for a person at a terminal. Everything else that reads wv's text
// (an agent, a pipe, a test, a golden file) gets the same bytes it always
// did, so painting is decided once per run and is off unless stdout is a
// terminal. JSON is never painted: nothing on the --json paths calls these.
//
// It is a package variable, not a field threaded through every renderer,
// because itemLine and factProvenance are plain functions shared by a dozen
// call sites and the process prints for exactly one stdout. main sets it
// once; nothing else writes it outside a test.
var painting bool

var sgrSequence = regexp.MustCompile("\x1b\\[[0-9;]*m")

// unpainted is for the rare line built by a shared renderer but written to
// stderr. Painting is decided by stdout, and stderr may be going somewhere
// else entirely (`wv next 2>log`), so what goes there is always plain.
func unpainted(s string) string { return sgrSequence.ReplaceAllString(s, "") }

// SGR parameters. The 256-colour violet and orange are the ones the logo and
// the board use; the states use the basic palette so they follow the
// terminal's theme.
const (
	sgrDim    = "2"
	sgrBold   = "1"
	sgrRed    = "31"
	sgrGreen  = "32"
	sgrYellow = "33"
	sgrCyan   = "36"
	sgrViolet = "38;5;141"
	sgrOrange = "38;5;208"
)

// wantColour decides whether this run paints.
//
//	WEAVE_COLOR=always|never  wins over everything: it is the explicit ask,
//	                          and `always` is how colour survives `| less -R`
//	NO_COLOR (any value)      off (https://no-color.org)
//	TERM=dumb                 off
//	otherwise                 on only when stdout is a terminal
func wantColour(stdout io.Writer) bool {
	switch os.Getenv("WEAVE_COLOR") {
	case "always":
		return true
	case "never":
		return false
	}
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	f, ok := stdout.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func paint(sgr, s string) string {
	if !painting || s == "" {
		return s
	}
	return "\x1b[" + sgr + "m" + s + "\x1b[0m"
}

func stateSGR(state string) string {
	switch state {
	case weave.StateWaiting:
		return sgrYellow
	case weave.StateReady:
		return sgrGreen
	case weave.StateDoing:
		return sgrCyan
	}
	return sgrDim // done, cancelled: finished business
}

// cState paints a state. width pads before painting: escape bytes inside a
// %-9s would be counted as columns and the table would drift.
func cState(state string, width int) string {
	return paint(stateSGR(state), fmt.Sprintf("%-*s", width, state))
}

func cID(s string) string   { return paint(sgrDim, s) }
func cFact(s string) string { return paint(sgrViolet, s) }
func cAsk(s string) string  { return paint(sgrOrange, s) }
func cWho(s string) string  { return paint(sgrBold, s) }
func cDim(s string) string  { return paint(sgrDim, s) }
func cGood(s string) string { return paint(sgrGreen, s) }
func cBad(s string) string  { return paint(sgrRed, s) }
