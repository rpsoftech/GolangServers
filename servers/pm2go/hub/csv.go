package hub

import (
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// CSV export helpers (dashboard export, see docs/knowledge-base/pm2go-dashboard-ux.md).
//
// Rules: RFC 4180 quoting through encoding/csv (CRLF line ends), UTF-8 without
// a byte order mark, and spreadsheet formula injection protection: a text cell
// that starts with = + - @ tab or carriage return gets a leading single quote,
// so Excel, LibreOffice and Sheets show it as text. Numbers and times that the
// hub formats itself never go through that guard, so negative numbers stay
// numbers.

// csvText makes a free-text cell safe to open in a spreadsheet.
func csvText(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// csvStream writes rows to an HTTP response as they are produced and flushes
// every csvFlushEvery rows, so a large export never sits in memory.
type csvStream struct {
	w   *csv.Writer
	rc  *http.ResponseController
	n   int
	err error
}

const csvFlushEvery = 500

// csvMaxRows bounds one export unless ?limit= asks for fewer.
const csvMaxRows = 200000

// newCSVStream sends the headers and the header row. name is the download file name without extension.
func newCSVStream(w http.ResponseWriter, name string, header ...string) *csvStream {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.csv"`)
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	s := &csvStream{w: cw, rc: http.NewResponseController(w)}
	s.err = cw.Write(header)
	return s
}

// row writes one row; cells are used as they are (call csvText for free text).
func (s *csvStream) row(cells ...string) {
	if s.err != nil {
		return
	}
	s.err = s.w.Write(cells)
	s.n++
	if s.n%csvFlushEvery == 0 {
		s.flush()
	}
}

func (s *csvStream) flush() {
	s.w.Flush()
	if s.err == nil {
		s.err = s.w.Error()
	}
	_ = s.rc.Flush() // not supported by every wrapper: the data still reaches the client
}

// done flushes the rest and reports whether the client kept reading.
func (s *csvStream) done() error { s.flush(); return s.err }

func csvTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}
func csvInt(v int64) string     { return strconv.FormatInt(v, 10) }
func csvFloat(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
func csvBool(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// csvLimit reads ?limit= (0 or missing = csvMaxRows).
func csvLimit(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if n <= 0 || n > csvMaxRows {
		return csvMaxRows
	}
	return n
}

// wantsCSV is true for ?format=csv.
func wantsCSV(r *http.Request) bool { return strings.EqualFold(r.URL.Query().Get("format"), "csv") }

// csvOr runs the CSV handler for ?format=csv and the JSON handler otherwise.
// It is registered inside the role wrapper of the route, so a CSV export needs
// exactly the role of the page data it exports.
func csvOr(jsonH, csvH http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if wantsCSV(r) {
			csvH(w, r)
			return
		}
		jsonH(w, r)
	}
}
