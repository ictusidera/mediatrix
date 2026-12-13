package bundle

type Request struct {
	Destination string   `json:"destination"`
	RequestID   string   `json:"request_id"`
	Format      string   `json:"format"`
	Files       []Source `json:"files"`
}

type Job struct {
	Manifest
	Direction  string `json:"direction"`
	Peer       string `json:"peer"`
	Status     string `json:"status"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

type Access struct {
	Name                string
	Operator            bool
	SendTo, ReceiveFrom []string
}
