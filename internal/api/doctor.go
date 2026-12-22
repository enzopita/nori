package api

// Problem is something that keeps a machine from running Nori.
type Problem struct {
	Check  string `json:"check"`
	Reason string `json:"reason"`
	// Fix is the command that solves it, for someone who can use sudo. On a
	// system whose commands Nori does not know, it says what to install.
	Fix string `json:"fix"`
}
