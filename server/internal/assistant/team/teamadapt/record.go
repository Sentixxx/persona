package teamadapt

// Record carries one turn's wire data. Each operation populates only its own fields.
type Record struct {
	Delta    string `json:"-"`
	Text     string `json:"text,omitempty"`
	RawJSON  string `json:"-"`
	Opened   bool   `json:"-"`
	Closed   bool   `json:"-"`
	Trailing bool   `json:"-"`

	ID       string   `json:"id,omitempty"`
	Op       string   `json:"op,omitempty"`
	Route    string   `json:"route,omitempty"`
	Reuse    string   `json:"reuse,omitempty"`
	Brief    string   `json:"brief,omitempty"`
	Intent   string   `json:"intent,omitempty"`
	Project  string   `json:"project,omitempty"`
	TodoID   string   `json:"todo_id,omitempty"`
	Question string   `json:"question,omitempty"`
	Options  []string `json:"options,omitempty"`

	Conversation string `json:"conversation,omitempty"`
	Turn         int64  `json:"turn,omitempty"`
	Key          string `json:"key,omitempty"`
	State        string `json:"state,omitempty"`
	Action       string `json:"action,omitempty"`

	Candidates []Record `json:"-"`
	HasLeader  bool     `json:"-"`
	AllowNew   bool     `json:"-"`
	RouteID    string   `json:"route_id,omitempty"`
	RouteKey   string   `json:"route_key,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Fallback   bool     `json:"-"`

	HasProject   bool   `json:"-"`
	HasDirectory bool   `json:"-"`
	CanIsolate   bool   `json:"-"`
	Allowed      bool   `json:"allowed,omitempty"`
	Purpose      string `json:"purpose,omitempty"`
	Workspace    string `json:"workspace,omitempty"`
	Readonly     bool   `json:"readonly,omitempty"`
	Approval     string `json:"approval,omitempty"`

	Status    string   `json:"status,omitempty"`
	Links     []string `json:"links,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}
