// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package elevate lets Kauri's window, which never has administrator rights
// itself, run one kauri command that does. Each command needs the approval of an
// administrator: through the UAC prompt on Windows, and polkit on Linux.
//
// Other programs of the same person can also start kauri this way, and can do
// much to the window. So what a command will do is fixed by its arguments, which
// is what the prompt can show. The channel between the two only carries passwords
// and other answers to the command, and the results back. Nothing that comes
// through it can change the command. Results never go through a file: a program
// with administrator rights that writes where someone else can put a link could
// be made to write anywhere.
package elevate

import (
	"errors"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/repo"
)

// Flag comes last on the command line of a command that the window started. Its
// value says how to reach the window: see Connect.
const Flag = "--window="

// stdio is the channel where the system can pass on standard input and output.
const stdio = "stdio"

// Question is something that a command needs to know and that can't be in its
// arguments, because other programs can see those.
type Question string

const (
	SMBPassword Question = "smb-password"
	S3AccessKey Question = "s3-access-key"
	S3SecretKey Question = "s3-secret-key"
	RecoveryKey Question = "recovery-key"
	KitGroup    Question = "kit-group" // one group of the recovery key, from the saved kit
)

// message is what a command tells the window: one JSON object for each.
type message struct {
	Started bool `json:"started,omitempty"` // always the first

	Question Question `json:"question,omitempty"`
	Group    int      `json:"group,omitempty"`   // for KitGroup
	Problem  string   `json:"problem,omitempty"` // why it asks again

	Kit *agent.Kit `json:"kit,omitempty"`

	Done      bool   `json:"done,omitempty"` // always the last
	Error     string `json:"error,omitempty"`
	Cancelled bool   `json:"cancelled,omitempty"`
	Result
}

// Result is what a command found out.
type Result struct {
	Text    string        `json:"text,omitempty"` // what it would print in a terminal
	Status  *agent.Status `json:"status,omitempty"`
	Backups []repo.Backup `json:"backups,omitempty"`
}

// answer is what the window tells a command.
type answer struct {
	Text string `json:"text"`
	Stop bool   `json:"stop,omitempty"`
}

// Errors callers can test for with errors.Is.
var (
	// ErrDeclined means that nobody gave the approval.
	ErrDeclined = errors.New("this wasn't approved, so nothing was changed")
	// ErrStopped means that the person stopped the command.
	ErrStopped = errors.New("stopped")
)
