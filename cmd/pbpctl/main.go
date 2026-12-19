// pbpctl is the Go implementation of the PBP-unrecorded events database CLI.
package main

import (
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	pbpincidents "github.com/LEVERKUSEN17/pbp-incidents"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/ingest"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/l2m"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/model"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/sqlutil"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/store"
	"github.com/LEVERKUSEN17/pbp-incidents/internal/summarize"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func usage() {
	fmt.Fprint(os.Stderr, `Usage: pbpctl [--db path] <command> [flags]

Commands:
  init        Create/migrate schema and seed taxonomy
  types       List taxonomy categories/subcategories/types
  ingest      Accept/absorb breaking-event JSON (--file path or -)
  summarize   Generate scoped digest/summary (JSON or Markdown)
  list        List incidents
  search      Search incidents
  show        Show incident with evidence and ingestion history
  export      Export incidents (json/csv/markdown)
  stats       Aggregate counts
  add         Manually add/absorb a single incident
  add-evidence Attach a source/video/quote to an incident
  update      Update incident status/classification/notes
  l2m sync    Fetch/import official NBA Last Two Minute Reports
`)
}

type multiString []string

func (m *multiString) String() string { return strings.Join(*m, ",") }
func (m *multiString) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func run(args []string) int {
	dbPath := store.DefaultDBPath()
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--db" && i+1 < len(args) {
			dbPath = args[i+1]
			i++
			continue
		}
		if strings.HasPrefix(a, "--db=") {
			dbPath = strings.TrimPrefix(a, "--db=")
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 {
		usage()
		return 2
	}
	cmd, cmdArgs := rest[0], rest[1:]
	switch cmd {
	case "init":
		return cmdInit(dbPath, cmdArgs)
	case "types":
		return cmdTypes(dbPath, cmdArgs)
	case "ingest":
		return cmdIngest(dbPath, cmdArgs)
	case "summarize":
		return cmdSummarize(dbPath, cmdArgs)
	case "list":
		return cmdList(dbPath, cmdArgs)
	case "search":
		return cmdSearch(dbPath, cmdArgs)
	case "show":
		return cmdShow(dbPath, cmdArgs)
	case "export":
		return cmdExport(dbPath, cmdArgs)
	case "stats":
		return cmdStats(dbPath, cmdArgs)
	case "add":
		return cmdAdd(dbPath, cmdArgs)
	case "add-evidence":
		return cmdAddEvidence(dbPath, cmdArgs)
	case "update":
		return cmdUpdate(dbPath, cmdArgs)
	case "l2m":
		return cmdL2M(dbPath, cmdArgs)
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", cmd)
		usage()
		return 2
	}
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

func printJSON(v any) int {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "json error:", err)
		return 1
	}
	fmt.Println(string(b))
	return 0
}

func cmdInit(dbPath string, args []string) int {
	fs := newFlagSet("init")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	metaRows, _ := sqlutil.QueryRows(s.DB, "SELECT key, value FROM meta")
	meta := map[string]string{}
	for _, r := range metaRows {
		meta[sqlutil.Str(r, "key")] = sqlutil.Str(r, "value")
	}
	counts := map[string]int64{}
	for _, table := range []string{
		"event_categories", "incident_types", "games", "unrecorded_events",
		"incident_evidence", "incident_ingestions", "l2m_reports", "incident_summaries",
	} {
		var n int64
		_ = s.DB.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n)
		counts[table] = n
	}
	return printJSON(map[string]any{
		"database": dbPath,
		"meta":     meta,
		"counts":   counts,
	})
}

func cmdTypes(dbPath string, args []string) int {
	fs := newFlagSet("types")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	tax := s.Tax
	if *asJSON {
		return printJSON(json.RawMessage(pbpincidents.TaxonomyJSON))
	}
	for _, code := range tax.CategoryOrder {
		cat := tax.Categories[code]
		fmt.Printf("\n[%s] %s\n", cat.Code, cat.Label)
		for _, sub := range cat.Subcategories {
			fmt.Printf("  (%s) %s\n", sub, tax.SubcategoryLabels[cat.Code+"."+sub])
			for _, tcode := range tax.TypeOrder {
				ti := tax.Types[tcode]
				if ti.CategoryCode == cat.Code && ti.SubcategoryCode == sub {
					breaking := ""
					if ti.BreakingDefault {
						breaking = " breaking-default"
					}
					fmt.Printf("    %-48s %s [default=%s%s]\n", ti.Code, ti.Label, ti.DefaultSeverity, breaking)
				}
			}
		}
	}
	return 0
}

func cmdIngest(dbPath string, args []string) int {
	fs := newFlagSet("ingest")
	file := fs.String("file", "", "JSON file path or - for stdin")
	format := fs.String("format", "json", "json or text")
	persist := fs.Bool("persist-summary", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *file == "" {
		fmt.Fprintln(os.Stderr, "--file is required")
		return 2
	}
	var raw []byte
	var err error
	if *file == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(*file)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "read error:", err)
		return 1
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		fmt.Fprintln(os.Stderr, "Invalid JSON:", err)
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	result, err := ingest.IngestPayload(s, payload)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Validation error:", err)
		return 2
	}
	if *persist {
		summaryJSON, _ := json.Marshal(result.Digest.Summary)
		_, _ = s.DB.Exec(
			`INSERT INTO incident_summaries(scope, scope_key, incident_count, summary_text, summary_json)
			 VALUES ('ingest_batch', ?, ?, ?, ?)`,
			result.GeneratedAt, result.Totals.Received, result.Digest.Text, string(summaryJSON),
		)
	}
	if *format == "text" {
		fmt.Println(result.Digest.Text)
	} else {
		printJSON(result)
	}
	if result.Totals.Rejected > 0 {
		return 1
	}
	return 0
}

func addFilterFlags(fs *flag.FlagSet) *summarize.Filters {
	f := &summarize.Filters{}
	fs.StringVar(&f.GameID, "game-id", "", "")
	fs.StringVar(&f.Team, "team", "", "")
	fs.StringVar(&f.Category, "category", "", "")
	fs.StringVar(&f.IncidentType, "type", "", "")
	fs.StringVar(&f.Severity, "severity", "", "")
	fs.StringVar(&f.Verification, "verification", "", "")
	fs.StringVar(&f.Status, "status", "", "")
	fs.BoolVar(&f.BreakingOnly, "breaking-only", false, "")
	fs.StringVar(&f.DateFrom, "date-from", "", "")
	fs.StringVar(&f.DateTo, "date-to", "", "")
	fs.StringVar(&f.Player, "player", "", "")
	return f
}

func resolveFilterType(s *store.Store, f *summarize.Filters) {
	if f.IncidentType != "" {
		if canonical, ok := s.Tax.ResolveType(f.IncidentType); ok {
			f.IncidentType = canonical
		}
	}
}

func cmdSummarize(dbPath string, args []string) int {
	fs := newFlagSet("summarize")
	f := addFilterFlags(fs)
	top := fs.Int("top", 10, "")
	format := fs.String("format", "json", "json or markdown")
	persist := fs.Bool("persist", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	resolveFilterType(s, f)
	summary, err := summarize.BuildSummary(s, *f, *top)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	var persistedID int64
	if *persist {
		scope, key := "global", ""
		if f.GameID != "" {
			scope, key = "game", f.GameID
		} else if f.DateFrom != "" || f.DateTo != "" {
			scope = "date_range"
			from, to := f.DateFrom, f.DateTo
			if from == "" {
				from = "*"
			}
			if to == "" {
				to = "*"
			}
			key = from + ".." + to
		}
		persistedID, err = summarize.PersistSummary(s, scope, key, summary)
		if err != nil {
			fmt.Fprintln(os.Stderr, "persist error:", err)
			return 1
		}
	}
	if *format == "markdown" {
		fmt.Println(summary.Text)
		if persistedID > 0 {
			fmt.Fprintf(os.Stderr, "\n[persisted summary_id=%d]\n", persistedID)
		}
		return 0
	}
	if persistedID > 0 {
		var m map[string]any
		b, _ := json.Marshal(summary)
		_ = json.Unmarshal(b, &m)
		m["summary_id"] = persistedID
		return printJSON(m)
	}
	return printJSON(summary)
}

func queryIncidents(s *store.Store, f summarize.Filters, limit int, order string) ([]map[string]any, error) {
	where, params := f.Where()
	if order == "" {
		order = "ORDER BY updated_at DESC, incident_id DESC"
	}
	query := "SELECT * FROM v_unrecorded_events " + where + " " + order
	if limit > 0 {
		query += " LIMIT ?"
		params = append(params, limit)
	}
	return sqlutil.QueryRows(s.DB, query, params...)
}

func printIncidentLine(r map[string]any) {
	when := "?"
	if sqlutil.IntPtr(r, "period") != nil {
		when = fmt.Sprintf("Q%d %s", sqlutil.Int(r, "period"), sqlutil.Str(r, "clock"))
	} else if sqlutil.Str(r, "clock") != "" {
		when = sqlutil.Str(r, "clock")
	}
	flags := []string{}
	if sqlutil.Bool(r, "is_breaking") {
		flags = append(flags, "BREAKING")
	}
	if ruling := sqlutil.Str(r, "ruling"); ruling != "" {
		flags = append(flags, "ruling="+ruling)
	}
	flagText := ""
	if len(flags) > 0 {
		flagText = " " + strings.Join(flags, ",")
	}
	team := sqlutil.Str(r, "team_abbr")
	if team == "" {
		team = "-"
	}
	fmt.Printf("#%d [%s] %s | %s | %s/%s | %s | sev=%s | %s | %s | evidence=%d%s\n",
		sqlutil.Int(r, "incident_id"), sqlutil.Str(r, "game_id"), when, team,
		sqlutil.Str(r, "category_code"), sqlutil.Str(r, "subcategory_code"),
		sqlutil.Str(r, "incident_type"), sqlutil.Str(r, "severity"),
		sqlutil.Str(r, "event_status"), sqlutil.Str(r, "verification_status"),
		sqlutil.Int(r, "evidence_count"), flagText)
	summary := sqlutil.Str(r, "summary")
	if summary == "" {
		summary = sqlutil.Str(r, "description")
	}
	fmt.Println("  ", summary)
}

func cmdList(dbPath string, args []string) int {
	fs := newFlagSet("list")
	f := addFilterFlags(fs)
	limit := fs.Int("limit", 20, "")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	resolveFilterType(s, f)
	rows, err := queryIncidents(s, *f, *limit, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if *asJSON {
		if rows == nil {
			rows = []map[string]any{}
		}
		return printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Println("No incidents found.")
		return 0
	}
	for _, r := range rows {
		printIncidentLine(r)
	}
	return 0
}

func cmdSearch(dbPath string, args []string) int {
	fs := newFlagSet("search")
	query := fs.String("query", "", "")
	f := addFilterFlags(fs)
	limit := fs.Int("limit", 20, "")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *query == "" {
		fmt.Fprintln(os.Stderr, "--query is required")
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	resolveFilterType(s, f)
	where, params := f.Where()
	like := "%" + *query + "%"
	searchClause := "(description LIKE ? OR summary LIKE ? OR primary_player LIKE ? OR opponent LIKE ? OR notes LIKE ? OR incident_type LIKE ? OR category_code LIKE ? OR COALESCE(incident_type_label, '') LIKE ?)"
	fullWhere := "WHERE " + searchClause
	if where != "" {
		fullWhere = where + " AND " + searchClause
	}
	params = append(params, like, like, like, like, like, like, like, like, *limit)
	rows, err := sqlutil.QueryRows(s.DB,
		"SELECT * FROM v_unrecorded_events "+fullWhere+" ORDER BY updated_at DESC, incident_id DESC LIMIT ?",
		params...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if *asJSON {
		if rows == nil {
			rows = []map[string]any{}
		}
		return printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Println("No incidents found.")
		return 0
	}
	for _, r := range rows {
		printIncidentLine(r)
	}
	return 0
}

func cmdShow(dbPath string, args []string) int {
	fs := newFlagSet("show")
	incidentID := fs.Int64("incident-id", 0, "")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *incidentID == 0 {
		fmt.Fprintln(os.Stderr, "--incident-id is required")
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	incident, err := sqlutil.QueryRowMap(s.DB,
		"SELECT * FROM v_unrecorded_events WHERE incident_id = ?", *incidentID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if incident == nil {
		fmt.Fprintf(os.Stderr, "Incident not found: %d\n", *incidentID)
		return 1
	}
	evidence, _ := sqlutil.QueryRows(s.DB,
		"SELECT * FROM incident_evidence WHERE incident_id = ? ORDER BY evidence_id", *incidentID)
	ingestions, _ := sqlutil.QueryRows(s.DB,
		"SELECT ingest_id, received_at, event_key, action, error FROM incident_ingestions WHERE incident_id = ? ORDER BY ingest_id", *incidentID)
	payload := map[string]any{"incident": incident, "evidence": evidence, "ingestions": ingestions}
	if *asJSON {
		return printJSON(payload)
	}
	keys := make([]string, 0, len(incident))
	for k := range incident {
		if k != "raw_json" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("%s: %v\n", k, incident[k])
	}
	fmt.Printf("\nevidence (%d):\n", len(evidence))
	for _, e := range evidence {
		delete(e, "content_hash")
		b, _ := json.Marshal(e)
		fmt.Println("  -", string(b))
	}
	fmt.Printf("\ningestions (%d):\n", len(ingestions))
	for _, ing := range ingestions {
		b, _ := json.Marshal(ing)
		fmt.Println("  -", string(b))
	}
	return 0
}

func cmdExport(dbPath string, args []string) int {
	fs := newFlagSet("export")
	f := addFilterFlags(fs)
	format := fs.String("format", "json", "json, csv, markdown")
	output := fs.String("output", "", "")
	limit := fs.Int("limit", 0, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	resolveFilterType(s, f)
	rows, err := queryIncidents(s, *f, *limit, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	var incidents []map[string]any
	for _, r := range rows {
		ev, _ := sqlutil.QueryRows(s.DB,
			"SELECT * FROM incident_evidence WHERE incident_id = ? ORDER BY evidence_id",
			sqlutil.Int(r, "incident_id"))
		r["evidence"] = ev
		incidents = append(incidents, r)
	}
	var out io.Writer = os.Stdout
	var fh *os.File
	if *output != "" {
		fh, err = os.Create(*output)
		if err != nil {
			fmt.Fprintln(os.Stderr, "open output:", err)
			return 1
		}
		defer fh.Close()
		out = fh
	}
	switch *format {
	case "json":
		if incidents == nil {
			incidents = []map[string]any{}
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		_ = enc.Encode(incidents)
	case "csv":
		w := csv.NewWriter(out)
		fields := []string{
			"incident_id", "game_id", "period", "clock", "occurred_at", "team_abbr",
			"category_code", "subcategory_code", "incident_type", "incident_type_label",
			"primary_player", "opponent", "severity", "event_status", "is_breaking",
			"ruling", "verification_status", "confidence", "source_type", "source_url",
			"video_url", "summary", "description", "absorption_count", "evidence_count",
		}
		_ = w.Write(fields)
		for _, inc := range incidents {
			rec := make([]string, len(fields))
			for i, field := range fields {
				rec[i] = sqlutil.Str(inc, field)
			}
			_ = w.Write(rec)
		}
		w.Flush()
	case "markdown":
		for _, inc := range incidents {
			when := "?"
			if sqlutil.IntPtr(inc, "period") != nil {
				when = fmt.Sprintf("Q%d %s", sqlutil.Int(inc, "period"), sqlutil.Str(inc, "clock"))
			}
			summary := sqlutil.Str(inc, "summary")
			if summary == "" {
				summary = sqlutil.Str(inc, "description")
			}
			fmt.Fprintf(out, "- **#%d** [%s] %s `%s/%s` `%s` sev=%s status=%s verification=%s — %s\n",
				sqlutil.Int(inc, "incident_id"), sqlutil.Str(inc, "game_id"), when,
				sqlutil.Str(inc, "category_code"), sqlutil.Str(inc, "subcategory_code"),
				sqlutil.Str(inc, "incident_type"), sqlutil.Str(inc, "severity"),
				sqlutil.Str(inc, "event_status"), sqlutil.Str(inc, "verification_status"), summary)
		}
	default:
		fmt.Fprintf(os.Stderr, "Unsupported format: %s\n", *format)
		return 2
	}
	if *output != "" {
		fmt.Fprintf(os.Stderr, "Exported %d incident(s) to %s\n", len(incidents), *output)
	}
	return 0
}

func cmdStats(dbPath string, args []string) int {
	fs := newFlagSet("stats")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	var incidents, breaking, games, evidence, ingestions, l2mReports, l2mParsed int64
	_ = s.DB.QueryRow("SELECT COUNT(*) FROM unrecorded_events").Scan(&incidents)
	_ = s.DB.QueryRow("SELECT COUNT(*) FROM unrecorded_events WHERE is_breaking=1").Scan(&breaking)
	_ = s.DB.QueryRow("SELECT COUNT(*) FROM games").Scan(&games)
	_ = s.DB.QueryRow("SELECT COUNT(*) FROM incident_evidence").Scan(&evidence)
	_ = s.DB.QueryRow("SELECT COUNT(*) FROM incident_ingestions").Scan(&ingestions)
	_ = s.DB.QueryRow("SELECT COUNT(*) FROM l2m_reports").Scan(&l2mReports)
	_ = s.DB.QueryRow("SELECT COUNT(*) FROM l2m_reports WHERE parse_status='parsed'").Scan(&l2mParsed)
	groupQueries := map[string]string{
		"by_category":     "SELECT category_code AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC",
		"by_type":         "SELECT incident_type AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC",
		"by_severity":     "SELECT severity AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC",
		"by_status":       "SELECT event_status AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC",
		"by_verification": "SELECT verification_status AS k, COUNT(*) AS n FROM unrecorded_events GROUP BY 1 ORDER BY n DESC",
	}
	groups := map[string]map[string]int64{}
	for name, q := range groupQueries {
		rows, _ := sqlutil.QueryRows(s.DB, q)
		m := map[string]int64{}
		for _, r := range rows {
			m[sqlutil.Str(r, "k")] = sqlutil.Int(r, "n")
		}
		groups[name] = m
	}
	if *asJSON {
		return printJSON(map[string]any{
			"incidents": incidents, "breaking": breaking, "games": games,
			"evidence": evidence, "ingestions": ingestions,
			"l2m_reports": l2mReports, "l2m_parsed": l2mParsed,
			"by_category": groups["by_category"], "by_type": groups["by_type"],
			"by_severity": groups["by_severity"], "by_status": groups["by_status"],
			"by_verification": groups["by_verification"],
		})
	}
	fmt.Printf("incidents: %d\nbreaking: %d\ngames: %d\nevidence: %d\ningestions: %d\nl2m_reports: %d\nl2m_parsed: %d\n",
		incidents, breaking, games, evidence, ingestions, l2mReports, l2mParsed)
	for _, name := range []string{"by_category", "by_type", "by_severity", "by_status", "by_verification"} {
		fmt.Println(name + ":")
		m := groups[name]
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if m[keys[i]] != m[keys[j]] {
				return m[keys[i]] > m[keys[j]]
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys {
			fmt.Printf("  %-45s %d\n", k, m[k])
		}
	}
	return 0
}

func cmdAdd(dbPath string, args []string) int {
	fs := newFlagSet("add")
	gameID := fs.String("game-id", "", "")
	incidentType := fs.String("type", "", "")
	description := fs.String("description", "", "")
	category := fs.String("category", "", "")
	subcategory := fs.String("subcategory", "", "")
	period := fs.Int("period", 0, "")
	clock := fs.String("clock", "", "")
	wallclock := fs.String("wallclock", "", "")
	occurredAt := fs.String("occurred-at", "", "")
	team := fs.String("team", "", "")
	player := fs.String("player", "", "")
	opponent := fs.String("opponent", "", "")
	playersInvolved := fs.String("players-involved", "", "")
	official := fs.String("official", "", "")
	callType := fs.String("call-type", "", "")
	difficulty := fs.String("difficulty", "", "")
	whistleCalled := fs.Bool("whistle-called", false, "")
	ruling := fs.String("ruling", "", "")
	ruleReference := fs.String("rule-reference", "", "")
	severity := fs.String("severity", "", "")
	impact := fs.String("impact", "", "")
	summary := fs.String("summary", "", "")
	notes := fs.String("notes", "", "")
	breaking := fs.Bool("breaking", false, "")
	eventStatus := fs.String("event-status", "", "")
	scoreAway := fs.Int("score-away", -1, "")
	scoreHome := fs.Int("score-home", -1, "")
	possessionTeam := fs.String("possession-team", "", "")
	sourceType := fs.String("source-type", "", "")
	sourceURL := fs.String("source-url", "", "")
	sourcePublishedAt := fs.String("source-published-at", "", "")
	confidence := fs.String("confidence", "", "")
	verificationStatus := fs.String("verification-status", "", "")
	videoURL := fs.String("video-url", "", "")
	videoStart := fs.String("video-start", "", "")
	videoEnd := fs.String("video-end", "", "")
	tags := fs.String("tags", "", "")
	sourceKey := fs.String("source-key", "", "")
	league := fs.String("league", "", "")
	season := fs.String("season", "", "")
	gameDate := fs.String("game-date", "", "")
	homeTeam := fs.String("home-team", "", "")
	homeAbbr := fs.String("home-abbr", "", "")
	awayTeam := fs.String("away-team", "", "")
	awayAbbr := fs.String("away-abbr", "", "")
	homeScore := fs.Int("home-score", -1, "")
	awayScore := fs.Int("away-score", -1, "")
	gameStatus := fs.String("game-status", "", "")
	venue := fs.String("venue", "", "")
	espnEventID := fs.String("espn-event-id", "", "")
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *gameID == "" || *incidentType == "" || *description == "" {
		fmt.Fprintln(os.Stderr, "--game-id, --type and --description are required")
		return 2
	}
	cls := map[string]any{"type": *incidentType}
	if *category != "" {
		cls["category"] = *category
	}
	if *subcategory != "" {
		cls["subcategory"] = *subcategory
	}
	payload := map[string]any{
		"game_id": *gameID, "description": *description, "classification": cls,
	}
	occurred := map[string]any{}
	if *period != 0 {
		occurred["period"] = *period
	}
	if *clock != "" {
		occurred["clock"] = *clock
	}
	if *wallclock != "" {
		occurred["wallclock"] = *wallclock
	}
	if *occurredAt != "" {
		occurred["occurred_at"] = *occurredAt
	}
	if len(occurred) > 0 {
		payload["occurred"] = occurred
	}
	if *team != "" {
		payload["team_abbr"] = *team
	}
	players := map[string]any{}
	if *player != "" {
		players["primary"] = *player
	}
	if *opponent != "" {
		players["opponent"] = *opponent
	}
	if *playersInvolved != "" {
		players["involved"] = strings.Split(*playersInvolved, ",")
	}
	if len(players) > 0 {
		payload["players"] = players
	}
	if *official != "" {
		payload["official"] = *official
	}
	if *callType != "" {
		payload["call_type"] = *callType
	}
	if *difficulty != "" {
		payload["difficulty"] = *difficulty
	}
	assessment := map[string]any{}
	if *whistleCalled {
		assessment["whistle_called"] = true
	}
	if *ruling != "" {
		assessment["ruling"] = *ruling
	}
	if *ruleReference != "" {
		assessment["rule_reference"] = *ruleReference
	}
	if *severity != "" {
		assessment["severity"] = *severity
	}
	if *impact != "" {
		assessment["impact"] = *impact
	}
	if len(assessment) > 0 {
		payload["assessment"] = assessment
	}
	if *summary != "" {
		payload["summary"] = *summary
	}
	if *notes != "" {
		payload["notes"] = *notes
	}
	if *breaking {
		payload["is_breaking"] = true
	}
	if *eventStatus != "" {
		payload["event_status"] = *eventStatus
	}
	if *tags != "" {
		var tagList []string
		for _, t := range strings.Split(*tags, ",") {
			if v := strings.TrimSpace(t); v != "" {
				tagList = append(tagList, v)
			}
		}
		payload["tags"] = tagList
	}
	source := map[string]any{}
	if *sourceType != "" {
		source["source_type"] = *sourceType
	}
	if *sourceURL != "" {
		source["url"] = *sourceURL
	}
	if *sourcePublishedAt != "" {
		source["published_at"] = *sourcePublishedAt
	}
	if *confidence != "" {
		source["confidence"] = *confidence
	}
	if *verificationStatus != "" {
		source["verification_status"] = *verificationStatus
	}
	if *videoURL != "" {
		source["video_url"] = *videoURL
	}
	if *videoStart != "" {
		source["video_start"] = *videoStart
	}
	if *videoEnd != "" {
		source["video_end"] = *videoEnd
	}
	if len(source) > 0 {
		payload["source"] = source
	}
	ctx := map[string]any{}
	if *scoreAway >= 0 {
		ctx["score_away"] = *scoreAway
	}
	if *scoreHome >= 0 {
		ctx["score_home"] = *scoreHome
	}
	if *possessionTeam != "" {
		ctx["possession_team"] = *possessionTeam
	}
	if len(ctx) > 0 {
		payload["context"] = ctx
	}
	game := map[string]any{}
	if *league != "" {
		game["league"] = *league
	}
	if *season != "" {
		game["season"] = *season
	}
	if *gameDate != "" {
		game["game_date"] = *gameDate
	}
	if *homeTeam != "" {
		game["home_team"] = *homeTeam
	}
	if *homeAbbr != "" {
		game["home_abbr"] = *homeAbbr
	}
	if *awayTeam != "" {
		game["away_team"] = *awayTeam
	}
	if *awayAbbr != "" {
		game["away_abbr"] = *awayAbbr
	}
	if *homeScore >= 0 {
		game["home_score"] = *homeScore
	}
	if *awayScore >= 0 {
		game["away_score"] = *awayScore
	}
	if *gameStatus != "" {
		game["status"] = *gameStatus
	}
	if *venue != "" {
		game["venue"] = *venue
	}
	if *espnEventID != "" {
		game["espn_event_id"] = *espnEventID
	}
	if len(game) > 0 {
		payload["game"] = game
	}
	if *sourceKey != "" {
		payload["source_key"] = *sourceKey
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	result, err := ingest.IngestPayload(s, payload)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Validation error:", err)
		return 2
	}
	first := result.Results[0]
	if first.Action == "rejected" {
		if *asJSON {
			printJSON(result)
		} else {
			fmt.Fprintln(os.Stderr, "Rejected:", first.Error)
		}
		return 1
	}
	if *asJSON {
		return printJSON(result)
	}
	id := int64(0)
	if first.IncidentID != nil {
		id = *first.IncidentID
	}
	actionLabel := first.Action
	if actionLabel != "" {
		actionLabel = strings.ToUpper(actionLabel[:1]) + actionLabel[1:]
	}
	fmt.Printf("%s incident_id=%d type=%s severity=%s verification=%s\n",
		actionLabel, id, first.Type, first.Severity, first.VerificationStatus)
	return 0
}

func cmdAddEvidence(dbPath string, args []string) int {
	fs := newFlagSet("add-evidence")
	incidentID := fs.Int64("incident-id", 0, "")
	sourceType := fs.String("source-type", "manual", "")
	url := fs.String("url", "", "")
	title := fs.String("title", "", "")
	publisher := fs.String("publisher", "", "")
	author := fs.String("author", "", "")
	publishedAt := fs.String("published-at", "", "")
	quote := fs.String("quote", "", "")
	videoURL := fs.String("video-url", "", "")
	videoStart := fs.String("video-start", "", "")
	videoEnd := fs.String("video-end", "", "")
	credibility := fs.String("credibility", "", "")
	primary := fs.Bool("primary", false, "")
	notes := fs.String("notes", "", "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *incidentID == 0 {
		fmt.Fprintln(os.Stderr, "--incident-id is required")
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	exists, err := sqlutil.QueryRowMap(s.DB, "SELECT incident_id FROM unrecorded_events WHERE incident_id = ?", *incidentID)
	if err != nil || exists == nil {
		fmt.Fprintf(os.Stderr, "Incident not found: %d\n", *incidentID)
		return 1
	}
	st, err := s.Tax.ValidateSourceType(*sourceType)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Validation error:", err)
		return 2
	}
	cred, err := s.Tax.ValidateConfidence(*credibility)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Validation error:", err)
		return 2
	}
	hash := model.ComputeEvidenceHash(st, *url, *videoURL, *videoStart, *videoEnd, *quote, *title, *publisher)
	existing, _ := sqlutil.QueryRowMap(s.DB,
		"SELECT evidence_id FROM incident_evidence WHERE incident_id = ? AND content_hash = ?",
		*incidentID, hash)
	if existing != nil {
		fmt.Printf("Evidence already exists evidence_id=%d for incident_id=%d\n",
			sqlutil.Int(existing, "evidence_id"), *incidentID)
		return 0
	}
	prim := 0
	if *primary {
		prim = 1
	}
	res, err := s.DB.Exec(
		`INSERT INTO incident_evidence(
		   incident_id, source_type, url, title, publisher, author,
		   published_at, quote, video_url, video_start, video_end,
		   credibility, is_primary, content_hash, notes
		 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		*incidentID, st, sqlutil.NullIfEmpty(*url), sqlutil.NullIfEmpty(*title),
		sqlutil.NullIfEmpty(*publisher), sqlutil.NullIfEmpty(*author),
		sqlutil.NullIfEmpty(*publishedAt), sqlutil.NullIfEmpty(*quote),
		sqlutil.NullIfEmpty(*videoURL), sqlutil.NullIfEmpty(*videoStart),
		sqlutil.NullIfEmpty(*videoEnd), sqlutil.NullIfEmpty(cred), prim,
		hash, sqlutil.NullIfEmpty(*notes),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	id, _ := res.LastInsertId()
	fmt.Printf("Saved evidence_id=%d for incident_id=%d\n", id, *incidentID)
	return 0
}

func cmdUpdate(dbPath string, args []string) int {
	fs := newFlagSet("update")
	incidentID := fs.Int64("incident-id", 0, "")
	verification := fs.String("verification-status", "", "")
	confidence := fs.String("confidence", "", "")
	severity := fs.String("severity", "", "")
	eventStatus := fs.String("event-status", "", "")
	incidentType := fs.String("incident-type", "", "")
	ruling := fs.String("ruling", "", "")
	notes := fs.String("notes", "", "")
	description := fs.String("description", "", "")
	summary := fs.String("summary", "", "")
	isBreaking := fs.String("is-breaking", "", "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *incidentID == 0 {
		fmt.Fprintln(os.Stderr, "--incident-id is required")
		return 2
	}
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	updates := map[string]any{}
	if *verification != "" {
		v, err := s.Tax.ValidateVerification(*verification)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Validation error:", err)
			return 2
		}
		updates["verification_status"] = v
	}
	if *confidence != "" {
		v, err := s.Tax.ValidateConfidence(*confidence)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Validation error:", err)
			return 2
		}
		updates["confidence"] = v
	}
	if *severity != "" {
		v, err := s.Tax.ValidateSeverity(*severity, "medium")
		if err != nil {
			fmt.Fprintln(os.Stderr, "Validation error:", err)
			return 2
		}
		updates["severity"] = v
	}
	if *eventStatus != "" {
		v, err := s.Tax.ValidateStatus(*eventStatus)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Validation error:", err)
			return 2
		}
		updates["event_status"] = v
	}
	if *incidentType != "" {
		ti, ok := s.Tax.TypeInfo(*incidentType)
		if !ok {
			fmt.Fprintln(os.Stderr, "Validation error: unknown incident type")
			return 2
		}
		updates["incident_type"] = ti.Code
		updates["category_code"] = ti.CategoryCode
		updates["subcategory_code"] = ti.SubcategoryCode
	}
	for field, val := range map[string]string{
		"ruling": *ruling, "notes": *notes, "description": *description, "summary": *summary,
	} {
		if val != "" {
			updates[field] = val
		}
	}
	if *isBreaking != "" {
		n, err := strconv.Atoi(*isBreaking)
		if err != nil || (n != 0 && n != 1) {
			fmt.Fprintln(os.Stderr, "--is-breaking must be 0 or 1")
			return 2
		}
		updates["is_breaking"] = n
	}
	if len(updates) == 0 {
		fmt.Fprintln(os.Stderr, "Nothing to update; provide at least one field flag")
		return 2
	}
	keys := make([]string, 0, len(updates))
	for k := range updates {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	params := make([]any, 0, len(keys)+1)
	for _, k := range keys {
		parts = append(parts, k+" = ?")
		params = append(params, updates[k])
	}
	params = append(params, *incidentID)
	res, err := s.DB.Exec(
		fmt.Sprintf("UPDATE unrecorded_events SET %s, updated_at = datetime('now') WHERE incident_id = ?", strings.Join(parts, ", ")),
		params...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fmt.Fprintf(os.Stderr, "Incident not found: %d\n", *incidentID)
		return 1
	}
	fmt.Printf("Updated incident_id=%d\n", *incidentID)
	return 0
}

func cmdL2M(dbPath string, args []string) int {
	if len(args) == 0 || args[0] != "sync" {
		fmt.Fprintln(os.Stderr, "Usage: pbpctl [--db path] l2m sync [flags]")
		return 2
	}
	fs := newFlagSet("l2m sync")
	season := fs.String("season", "2026-27", "")
	indexURL := fs.String("index-url", "", "")
	var gameIDs multiString
	fs.Var(&gameIDs, "game-id", "NBA game ID (repeatable)")
	limit := fs.Int("limit", -1, "")
	force := fs.Bool("force", false, "")
	delay := fs.Float64("delay", 0.1, "delay between requests in seconds")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	hasLimit := false
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "limit" {
			hasLimit = true
		}
	})
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	defer s.Close()
	stats, err := l2m.SyncReports(s, l2m.Options{
		Season: *season, IndexURL: *indexURL, GameIDs: gameIDs,
		Limit: *limit, HasLimit: hasLimit, Force: *force,
		Delay: time.Duration(*delay * float64(time.Second)),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if stats.Failed > 0 {
		return 1
	}
	return 0
}
