//go:build !unix

package tui

// queryTerminal is not implemented here (reading console replies with a
// timeout needs platform code); detection falls back to environment hints.
func queryTerminal() termReply { return termReply{} }
