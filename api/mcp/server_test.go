package mcpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"
	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/elgatito/elementum/config"
)

// Once: reading it takes longer than the tests.
var readSpec = sync.OnceValues(func() (*openapi3.T, error) { return openapi3.NewLoader().LoadFromFile("../json/openapi.yaml") })

func loadSpec(t *testing.T) *openapi3.T {
	t.Helper()
	doc, err := readSpec()
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// fakeAPI stands in for /api: it checks each request against openapi.yaml, records it and gives a canned answer.
type fakeAPI struct {
	t      *testing.T
	router routers.Router

	status   int
	answer   string
	requests []string // "METHOD /api/path?query"
	bodies   []string
	auth     string // "login:password" of the last request
}

func (f *fakeAPI) handle(c *gin.Context) {
	body, _ := io.ReadAll(c.Request.Body)
	f.requests = append(f.requests, c.Request.Method+" "+c.Request.URL.String())
	f.bodies = append(f.bodies, string(body))
	user, pass, _ := c.Request.BasicAuth()
	f.auth = user + ":" + pass

	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	route, params, err := f.router.FindRoute(c.Request)
	if err == nil {
		err = openapi3filter.ValidateRequest(c.Request.Context(), &openapi3filter.RequestValidationInput{
			Request: c.Request, Route: route, PathParams: params,
			Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
		})
	}
	if err != nil {
		f.t.Errorf("%s %s does not match openapi.yaml: %v", c.Request.Method, c.Request.URL, err)
	}
	c.Data(f.status, "application/json", []byte(f.answer))
}

// newEngine is /mcp next to a fake /api, on a real listener.
func newEngine(t *testing.T) (*fakeAPI, string) {
	t.Helper()
	router, err := legacy.NewRouter(loadSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeAPI{t: t, router: router, status: http.StatusOK, answer: `{}`}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	Register(r, "1.2.3")
	r.Any("/api/*path", f.handle)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return f, srv.URL + "/mcp"
}

// newClient connects the SDK's own client.
func newClient(t *testing.T) (*fakeAPI, *mcp.ClientSession) {
	t.Helper()
	f, url := newEngine(t)
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: url}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return f, s
}

func callTool(t *testing.T, s *mcp.ClientSession, tool, args string) (text string, isError bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if len(res.Content) != 1 || res.StructuredContent != nil {
		t.Fatalf("%s: want one text and nothing else: %+v", tool, res)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

// toolCall is a tool with its arguments, and the API requests it has to make.
type toolCall struct {
	tool, args string
	want       []string
}

func checkTools(t *testing.T, calls []toolCall) {
	t.Helper()
	f, s := newClient(t)
	for _, tt := range calls {
		f.requests = nil
		if text, isError := callTool(t, s, tt.tool, tt.args); isError {
			t.Errorf("%s %s: %s", tt.tool, tt.args, text)
		}
		if !slices.Equal(f.requests, tt.want) {
			t.Errorf("%s %s: requests %q, want %q", tt.tool, tt.args, f.requests, tt.want)
		}
	}
}

func TestToolList(t *testing.T) {
	_, s := newClient(t)
	res, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var readOnly, changing, destructive []string
	for _, tool := range res.Tools {
		if tool.Description == "" {
			t.Errorf("%s has no description", tool.Name)
		}
		switch a := tool.Annotations; {
		case a.ReadOnlyHint:
			readOnly = append(readOnly, tool.Name)
		case a.DestructiveHint != nil && !*a.DestructiveHint:
			changing = append(changing, tool.Name)
		default:
			destructive = append(destructive, tool.Name)
		}
	}
	for want, got := range map[string][]string{
		"discover_titles get_person_credits get_season get_title list_genres list_library list_next_up list_titles list_torrent_files list_torrents " +
			"list_tracker search_people search_titles search_torrents": readOnly,
		"add_to_library add_torrent assign_torrent control_torrent set_torrent_files set_tracker_listed set_watched": changing,
		"remove_from_library remove_torrent": destructive,
	} {
		if slices.Sort(got); strings.Join(got, " ") != want {
			t.Errorf("got %v, want %s", got, want)
		}
	}
}

func TestAnswers(t *testing.T) {
	f, s := newClient(t)
	const args = `{"query":"x","type":"movie"}`
	for _, tt := range []struct {
		status       int
		answer, text string
		isError      bool
	}{
		{200, `{"id":9223372036854775807,"rating":7.50,"poster":"p","title":"A & B"}`, `{"id":9223372036854775807,"rating":7.50,"title":"A & B"}`, false},
		{204, ``, `done`, false},
		{404, `{"error":{"code":"not_found","message":"no such title"}}`, `not_found: no such title`, true},
		{500, `oops`, `HTTP 500 Internal Server Error`, true},
	} {
		f.status, f.answer = tt.status, tt.answer
		if text, isError := callTool(t, s, "search_titles", args); text != tt.text || isError != tt.isError {
			t.Errorf("%d: got %q (error %v)", tt.status, text, isError)
		}
	}

	f.requests = nil
	for _, bad := range []string{`{"query":"x"}`, `{"query":"x","type":"movies"}`, `{"query":"x","type":"movie","extra":1}`} {
		if text, isError := callTool(t, s, "search_titles", bad); !isError {
			t.Errorf("%s accepted: %s", bad, text)
		}
	}
	if len(f.requests) != 0 {
		t.Errorf("requests for bad arguments: %q", f.requests)
	}
}

// The path takes its arguments and arrays repeat their query key.
func TestArguments(t *testing.T) {
	f, _ := newClient(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Any("/api/*path", f.handle)
	s := newServer(r, "1")

	type args struct {
		Media mediaKind `json:"media"`
		Genre []int     `json:"genre,omitempty"`
		Year  string    `json:"year,omitempty"`
	}
	add(s, &mcp.Tool{Name: "discover"}, route[args]("GET /search/{media}/advanced"))
	st, ct := mcp.NewInMemoryTransports()
	if _, err := s.mcp.Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	callTool(t, cs, "discover", `{"media":"movies","genre":[28,12],"year":"2000-"}`)
	if want := "GET /api/search/movies/advanced?genre=28&genre=12&year=2000-"; !slices.Equal(f.requests, []string{want}) {
		t.Errorf("requests %q, want %q", f.requests, want)
	}
}

func TestLogin(t *testing.T) {
	oldLogin, oldPassword := config.Args.LocalLogin, config.Args.LocalPassword
	t.Cleanup(func() { config.Args.LocalLogin, config.Args.LocalPassword = oldLogin, oldPassword })

	// A reverse proxy on the same machine sends its public name to the loopback address.
	proxied := func(url string) int {
		req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Host = "elementum.example.org"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	config.Args.LocalLogin, config.Args.LocalPassword = "", ""
	_, url := newEngine(t)
	if status := proxied(url); status != http.StatusForbidden {
		t.Errorf("without login: status %d, want 403", status)
	}

	config.Args.LocalLogin, config.Args.LocalPassword = "user", "secret"
	f, s := newClient(t)
	callTool(t, s, "search_titles", `{"query":"x","type":"movie"}`)
	if f.auth != "user:secret" {
		t.Errorf("auth %q", f.auth)
	}
	_, url = newEngine(t)
	if status := proxied(url); status != http.StatusOK {
		t.Errorf("with login: status %d, want 200", status)
	}
}

func TestOldClient(t *testing.T) {
	_, url := newEngine(t)
	post := func(version, body string) string {
		req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if version != "" {
			req.Header.Set("MCP-Protocol-Version", version)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", res.StatusCode, b)
		}
		return string(b)
	}
	got := post("", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"old","version":"1"}}}`)
	if !strings.Contains(got, `"protocolVersion":"2025-06-18"`) || !strings.Contains(got, `"capabilities":{"tools":{}}`) {
		t.Errorf("initialize: %s", got)
	}
	if got := post("2025-06-18", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); !strings.Contains(got, `"search_titles"`) {
		t.Errorf("tools/list: %s", got)
	}

	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d, want 405", res.StatusCode)
	}
}

func TestSlim(t *testing.T) {
	cast := strings.Repeat(`{"name":"a","profile":"x"},`, 16)
	var v any
	if err := decode([]byte(`{"poster":"p","backdrop":null,"videos":[1],"images":{},"tagline":null,"items":[{"uri":"magnet:?x","still":"s","seeds":0}],`+
		`"cast":[`+strings.TrimSuffix(cast, ",")+`],"crew":[{"job":"Director"},{"job":"Gaffer","department":"Lighting"},{"job":"Screenplay","department":"Writing"},{"job":"Creator"}]}`), &v); err != nil {
		t.Fatal(err)
	}
	got := slim(v).(map[string]any)
	if n := len(got["cast"].([]any)); n != 15 {
		t.Errorf("cast %d", n)
	}
	delete(got, "cast")
	b, _ := json.Marshal(got)
	if want := `{"crew":[{"job":"Director"},{"department":"Writing","job":"Screenplay"},{"job":"Creator"}],"items":[{"seeds":0}]}`; string(b) != want {
		t.Errorf("got %s", b)
	}
}

func TestEnums(t *testing.T) {
	doc := loadSpec(t)
	named := func(names ...string) (values []any) {
		for _, name := range names {
			for _, v := range doc.Components.Schemas[name].Value.Enum {
				if !slices.Contains(values, v) {
					values = append(values, v)
				}
			}
		}
		return values
	}
	// the last segments of the paths under prefix
	segments := func(prefix string, names ...any) []any {
		for _, name := range names {
			if doc.Paths.Value(prefix+name.(string)) == nil {
				t.Errorf("no path %s%s", prefix, name)
			}
		}
		return names
	}
	advanced := func(name string) string {
		return doc.Paths.Value("/search/{media}/advanced").Get.Parameters.GetByInAndName("query", name).Schema.Value.Items.Value.Pattern
	}

	want := map[reflect.Type][]any{
		reflect.TypeFor[mediaKind]():     named("MediaKind"),
		reflect.TypeFor[titleType]():     named("SearchType", "MediaType"),
		reflect.TypeFor[listName]():      named("MovieListName", "ShowListName"),
		reflect.TypeFor[searchSort]():    named("SearchSort"),
		reflect.TypeFor[libraryState]():  named("LibraryState"),
		reflect.TypeFor[librarySort]():   named("LibrarySort"),
		reflect.TypeFor[sortOrder]():     named("LibraryOrder"),
		reflect.TypeFor[watchedKind]():   named("WatchedKind"),
		reflect.TypeFor[trackerList]():   segments("/tracker/{media}/", "watchlist", "collection"),
		reflect.TypeFor[torrentAction](): segments("/torrents/{info_hash}/", "pause", "resume", "recheck"),
	}
	patterns := map[reflect.Type]string{
		reflect.TypeFor[infoHash]():     doc.Components.Parameters["InfoHashParam"].Value.Schema.Value.Pattern,
		reflect.TypeFor[countryCode]():  advanced("country"),
		reflect.TypeFor[languageCode](): advanced("language"),
	}
	for typ, got := range schemas {
		if p, ok := patterns[typ]; ok {
			if got.Pattern != p {
				t.Errorf("%v: pattern %q, openapi.yaml has %q", typ, got.Pattern, p)
			}
			continue
		}
		sorted := func(l []any) []string {
			s := make([]string, len(l))
			for i, v := range l {
				s[i] = v.(string)
			}
			slices.Sort(s)
			return s
		}
		if !slices.Equal(sorted(got.Enum), sorted(want[typ])) {
			t.Errorf("%v: %v, openapi.yaml has %v", typ, got.Enum, want[typ])
		}
	}
}
