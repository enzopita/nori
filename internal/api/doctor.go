package api

// Problem is something that keeps a machine from running Nori.
type Problem struct {
	Check  string `json:"check"`
	Reason string `json:"reason"`
	Fix    string `json:"fix"` // the command that solves it, for someone who can use sudo
}
