// Package cassette implements HTTP record/replay for deterministic provider
// evaluation.
//
// A cassette is a set of HTTP request/response pairs recorded from a real
// provider API. Each interaction is keyed by the scenario run that sent it
// and the position of the request within the run; replay answers the n-th
// request of a run with the interaction of the same key, when the request
// body is still the recorded one. Cassettes are stored as NDJSON (one JSON
// object per line) so they diff cleanly in git and are easy to inspect by
// hand.
package cassette

import (
	"bufio"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"time"
)

// SchemaVersion identifies the on-disk cassette format. Bump when the layout
// changes in a way that breaks parsers.
const SchemaVersion = 2

// Meta is the first line of a cassette file.
type Meta struct {
	Kind          string    `json:"kind"` // always "meta"
	SchemaVersion int       `json:"schema_version"`
	Provider      string    `json:"provider"`
	ModelVersion  string    `json:"model_version"`
	RecordedAt    time.Time `json:"recorded_at"`
	Notes         string    `json:"notes,omitempty"`
}

// Run identifies one run of a scenario: its id, without the cursor position
// suffix of expanded scenarios, and the cursor it starts at.
type Run struct {
	Scenario string `json:"scenario"`
	Row      int    `json:"row"` // 1-based
	Col      int    `json:"col"` // 0-based, in bytes
}

// Key identifies the request of an interaction: the n-th request of a run.
type Key struct {
	Run
	Step int `json:"step"` // 1-based
}

func (k Key) String() string {
	return fmt.Sprintf("%s@%d:%d step %d", k.Scenario, k.Row, k.Col, k.Step)
}

func compareKeys(a, b Key) int {
	return cmp.Or(
		cmp.Compare(a.Scenario, b.Scenario),
		cmp.Compare(a.Row, b.Row),
		cmp.Compare(a.Col, b.Col),
		cmp.Compare(a.Step, b.Step),
	)
}

// Interaction captures one HTTP request and its response.
type Interaction struct {
	Request    RecordedRequest  `json:"-"`
	Response   RecordedResponse `json:"-"`
	DurationMs int64            `json:"-"`
}

// RecordedRequest captures the outbound request.
type RecordedRequest struct {
	Kind        string            `json:"kind"` // "request"
	Interaction int               `json:"interaction"`
	Key         Key               `json:"key"`
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers,omitempty"`
	BodyB64     string            `json:"body_b64,omitempty"`
}

// RecordedResponse captures the response that came back.
type RecordedResponse struct {
	Kind        string            `json:"kind"` // "response"
	Interaction int               `json:"interaction"`
	Status      int               `json:"status"`
	Headers     map[string]string `json:"headers,omitempty"`
	BodyB64     string            `json:"body_b64,omitempty"`
	DurationMs  int64             `json:"duration_ms"`
}

// Cassette is a list of interactions with distinct keys, plus metadata.
type Cassette struct {
	Meta         Meta
	Interactions []Interaction
}

// Find returns the interaction recorded for key.
func (c *Cassette) Find(key Key) (Interaction, bool) {
	for _, it := range c.Interactions {
		if it.Request.Key == key {
			return it, true
		}
	}
	return Interaction{}, false
}

// Merge returns a cassette with the metadata of rec and the interactions of
// c and rec, where the interactions of rec replace every interaction of c
// recorded for one of their runs. Interactions are sorted by key.
func (c *Cassette) Merge(rec *Cassette) *Cassette {
	replaced := map[Run]bool{}
	for _, it := range rec.Interactions {
		replaced[it.Request.Key.Run] = true
	}
	out := &Cassette{Meta: rec.Meta}
	for _, it := range c.Interactions {
		if !replaced[it.Request.Key.Run] {
			out.Interactions = append(out.Interactions, it)
		}
	}
	out.Interactions = append(out.Interactions, rec.Interactions...)
	slices.SortStableFunc(out.Interactions, func(a, b Interaction) int {
		return compareKeys(a.Request.Key, b.Request.Key)
	})
	return out
}

// TotalDurationMs returns the sum of recorded durations across all
// interactions.
func (c *Cassette) TotalDurationMs() int64 {
	var total int64
	for _, it := range c.Interactions {
		total += it.DurationMs
	}
	return total
}

// New returns an empty cassette with metadata filled in.
func New(provider, modelVersion string) *Cassette {
	return &Cassette{
		Meta: Meta{
			Kind:          "meta",
			SchemaVersion: SchemaVersion,
			Provider:      provider,
			ModelVersion:  modelVersion,
			RecordedAt:    time.Now().UTC(),
		},
	}
}

// Parse reads NDJSON from r into a Cassette.
func Parse(r io.Reader) (*Cassette, error) {
	c := &Cassette{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024) // up to 16MB per line
	seenMeta := false
	pending := make(map[int]*Interaction)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var probe struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			return nil, fmt.Errorf("cassette: invalid line: %w", err)
		}
		switch probe.Kind {
		case "meta":
			if seenMeta {
				return nil, fmt.Errorf("cassette: duplicate meta line")
			}
			if err := json.Unmarshal(line, &c.Meta); err != nil {
				return nil, fmt.Errorf("cassette: invalid meta: %w", err)
			}
			if c.Meta.SchemaVersion != SchemaVersion {
				return nil, fmt.Errorf("cassette: schema version %d, want %d", c.Meta.SchemaVersion, SchemaVersion)
			}
			seenMeta = true
		case "request":
			var req RecordedRequest
			if err := json.Unmarshal(line, &req); err != nil {
				return nil, fmt.Errorf("cassette: invalid request: %w", err)
			}
			it := pending[req.Interaction]
			if it == nil {
				it = &Interaction{}
				pending[req.Interaction] = it
			}
			it.Request = req
		case "response":
			var resp RecordedResponse
			if err := json.Unmarshal(line, &resp); err != nil {
				return nil, fmt.Errorf("cassette: invalid response: %w", err)
			}
			it := pending[resp.Interaction]
			if it == nil {
				it = &Interaction{}
				pending[resp.Interaction] = it
			}
			it.Response = resp
			it.DurationMs = resp.DurationMs
		default:
			return nil, fmt.Errorf("cassette: unknown kind %q", probe.Kind)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("cassette: read error: %w", err)
	}
	if !seenMeta {
		return nil, fmt.Errorf("cassette: missing meta line")
	}

	ids := make([]int, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	keys := map[Key]bool{}
	for _, id := range ids {
		it := pending[id]
		if it.Request.Kind == "" {
			return nil, fmt.Errorf("cassette: interaction %d missing request", id)
		}
		if it.Response.Kind == "" {
			return nil, fmt.Errorf("cassette: interaction %d missing response", id)
		}
		key := it.Request.Key
		if key.Scenario == "" || key.Row < 1 || key.Col < 0 || key.Step < 1 {
			return nil, fmt.Errorf("cassette: interaction %d has an invalid key %+v", id, key)
		}
		if keys[key] {
			return nil, fmt.Errorf("cassette: interaction %d repeats the key %s", id, key)
		}
		keys[key] = true
		c.Interactions = append(c.Interactions, *it)
	}
	return c, nil
}

// Save writes the cassette to path as NDJSON.
func (c *Cassette) Save(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create cassette: %w", err)
	}
	defer f.Close()
	return c.Write(f)
}

// Write serializes the cassette as NDJSON to w.
func (c *Cassette) Write(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	meta := c.Meta
	meta.Kind = "meta"
	meta.SchemaVersion = SchemaVersion
	if err := enc.Encode(meta); err != nil {
		return err
	}
	for i := range c.Interactions {
		req := c.Interactions[i].Request
		req.Kind = "request"
		req.Interaction = i
		if err := enc.Encode(req); err != nil {
			return err
		}
		resp := c.Interactions[i].Response
		resp.Kind = "response"
		resp.Interaction = i
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return nil
}

// EncodeBody base64-encodes a body for storage.
func EncodeBody(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(b)
}

// DecodeBody returns the raw bytes of a stored body.
func DecodeBody(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(s)
}
