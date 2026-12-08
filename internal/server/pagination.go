package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

const (
	minSeriesMembers = 4
	groupExamples    = 3
)

func fingerprint(v interface{}) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(h[:])
}
func paginateObjects(objects []objectInfo, args map[string]interface{}, instance, typ, pattern string) ([]objectInfo, bool, string, error) {
	bad := func() ([]objectInfo, bool, string, error) {
		return nil, false, "", fmt.Errorf("invalid pagination options or stale cursor/group")
	}
	size := 1000
	if v, ok := args["page_size"]; ok {
		n, ok := v.(float64)
		if !ok || n < 1 || n > 1000 || n != float64(int(n)) {
			return bad()
		}
		size = int(n)
	}
	grouping := true
	if v, ok := args["group_shards"]; ok {
		var valid bool
		grouping, valid = v.(bool)
		if !valid {
			return bad()
		}
	}
	gid := ""
	if v, ok := args["group_id"]; ok {
		var valid bool
		gid, valid = v.(string)
		if !valid {
			return bad()
		}
	}
	cur := ""
	if v, ok := args["cursor"]; ok {
		var valid bool
		cur, valid = v.(string)
		if !valid {
			return bad()
		}
	}
	sort.Slice(objects, func(i, j int) bool {
		a, b := objects[i], objects[j]
		return a.Schema+"\x00"+a.Name+"\x00"+a.Type < b.Schema+"\x00"+b.Name+"\x00"+b.Type
	})
	series := groupTableSeries(objects, instance)
	out := []objectInfo{}
	if gid != "" {
		var expanded *tableSeries
		for _, s := range series {
			if s.info.GroupID == gid {
				expanded = s
				break
			}
		}
		if expanded == nil {
			return bad()
		}
		out = append(out, expanded.members...)
	} else {
		seen := map[*tableSeries]bool{}
		for _, o := range objects {
			s := series[tableKey(o)]
			if !grouping || s == nil || o.Type != "table" {
				out = append(out, o)
				continue
			}
			if !seen[s] {
				out = append(out, s.info)
				seen[s] = true
			}
		}
	}
	binding := fingerprint([]interface{}{instance, typ, pattern, grouping, gid, out})
	offset := 0
	if cur != "" {
		var c struct {
			Binding string
			Offset  int
		}
		b, e := base64.RawURLEncoding.DecodeString(cur)
		if e != nil {
			return bad()
		}
		if json.Unmarshal(b, &c) != nil || c.Binding != binding || c.Offset < 0 || c.Offset >= len(out) {
			return bad()
		}
		offset = c.Offset
	}
	end := offset + size
	if end > len(out) {
		end = len(out)
	}
	next := ""
	more := end < len(out)
	if more {
		b, _ := json.Marshal(struct {
			Binding string
			Offset  int
		}{binding, end})
		next = base64.RawURLEncoding.EncodeToString(b)
	}
	return out[offset:end], more, next, nil
}

// tableSeries is a group of tables whose names differ only by a suffix that
// counts or dates them: shards, hash partitions, or time partitions.
type tableSeries struct {
	info    objectInfo   // the table_group entry shown in listings
	members []objectInfo // member tables in suffix order
}

// seriesName is a table name split into a base and a varying suffix token:
// orders_p2024_01 is base "orders", p true, token "2024_01".
type seriesName struct {
	obj   objectInfo
	base  string
	p     bool   // the suffix starts with "p" (pg_partman and hash partition style)
	token string // the suffix without "p"
	shape string // "short", or the token with every digit replaced by '9'
}

// dateLayouts maps the shape of a date suffix to the calendar fields it
// encodes, in order: Y year, M month, D day, h hour, m minute, s second,
// W week, Q quarter. They cover pg_partman v4 (YYYY_MM, YYYYwWW, ...) and v5
// (YYYYMMDD_HHMMSS) names and the PostgreSQL documentation's y2006m02.
var dateLayouts = map[string]string{
	"9999_99":           "YM",
	"9999_99_99":        "YMD",
	"9999_99_99_99":     "YMDh",
	"9999_99_99_9999":   "YMDhm",
	"9999_99_99_999999": "YMDhms",
	"99999999_999999":   "YMDhms",
	"9999w99":           "YW",
	"9999q9":            "YQ",
	"y9999m99":          "YM",
}

// compactDates maps the width of an all-digit suffix to the calendar fields it
// encodes when every member of the series is a valid date (log_20240115).
var compactDates = map[int]string{6: "YM", 8: "YMD", 10: "YMDh", 12: "YMDhm", 14: "YMDhms"}

var dateFields = map[rune]struct{ width, min, max int }{
	'Y': {4, 1900, 2199}, 'M': {2, 1, 12}, 'D': {2, 1, 31}, 'h': {2, 0, 23},
	'm': {2, 0, 59}, 's': {2, 0, 59}, 'W': {2, 1, 53}, 'Q': {1, 1, 4},
}

func tableKey(o objectInfo) string { return o.Schema + "\x00" + o.Name }

// groupTableSeries finds table series of at least minSeriesMembers tables
// that share a schema, base name, and suffix family. It indexes each series
// by the tableKey of every member.
func groupTableSeries(objects []objectInfo, instance string) map[string]*tableSeries {
	buckets := map[string][]seriesName{}
	for _, o := range objects {
		if o.Type != "table" {
			continue
		}
		if s, ok := parseSeries(o); ok {
			key := strings.Join([]string{s.obj.Schema, s.base, strconv.FormatBool(s.p), s.shape}, "\x00")
			buckets[key] = append(buckets[key], s)
		}
	}
	index := map[string]*tableSeries{}
	for _, bucket := range buckets {
		rule, members := classifySeries(bucket)
		if len(members) < minSeriesMembers {
			continue
		}
		sortSeries(rule, members)
		first, last := members[0], members[len(members)-1]
		separator := "_"
		if first.p {
			separator = "_p"
		}
		s := &tableSeries{info: objectInfo{
			Kind:        "table_group",
			Schema:      first.obj.Schema,
			Prefix:      first.base,
			Rule:        rule,
			NamePattern: first.base + separator + "{" + first.token + ".." + last.token + "}",
			MemberCount: len(members),
		}}
		for i, m := range members {
			if i < groupExamples {
				s.info.Examples = append(s.info.Examples, m.obj.Name)
			}
			s.members = append(s.members, m.obj)
			index[tableKey(m.obj)] = s
		}
		key := fingerprint([]string{first.obj.Schema, first.base, strconv.FormatBool(first.p), rule, first.shape})
		s.info.GroupID = fingerprint([]string{instance, key})
	}
	return index
}

// parseSeries splits a table name at the first underscore whose remainder is
// a series suffix, so the longest suffix wins: log_2024_01_15 is a daily
// series of log, not a series of log_2024_01. An optional "p" before a digit
// is recorded separately. Recognised suffixes are 1-4 digit or hex tokens,
// longer digit runs, and the date layouts in dateLayouts.
func parseSeries(o objectInfo) (seriesName, bool) {
	name := o.Name
	for i := 1; i < len(name)-1; i++ {
		if name[i] != '_' {
			continue
		}
		s := seriesName{obj: o, base: name[:i], token: name[i+1:]}
		if len(s.token) > 1 && s.token[0] == 'p' && isDigit(s.token[1]) {
			s.token, s.p = s.token[1:], true
		}
		shape := digitShape(s.token)
		switch {
		case len(s.token) <= 4 && isHex(s.token):
			s.shape = "short"
		case len(s.token) > 4 && isDigits(s.token):
			s.shape = shape
		case validDate(s.token, dateLayouts[shape]):
			s.shape = shape
		default:
			continue
		}
		return s, true
	}
	return seriesName{}, false
}

// classifySeries names the rule of one bucket and returns the members that
// follow it. Short suffixes are decimal when all digits and hex only when
// they share a width and mix digits with letters, so words (beef, cafe) and
// language codes (de, fa) are not mistaken for shards; otherwise only the
// all-digit members form a decimal series.
func classifySeries(bucket []seriesName) (string, []seriesName) {
	shape := bucket[0].shape
	if shape != "short" {
		if _, ok := dateLayouts[shape]; ok {
			return "date", bucket
		}
		fields, ok := compactDates[len(shape)]
		for _, s := range bucket {
			ok = ok && validDate(s.token, fields)
		}
		if ok {
			return "date", bucket
		}
		return "decimal", bucket
	}
	digits := []seriesName{}
	width := len(bucket[0].token)
	sameWidth, hasDigit, hasLetter, mixed := true, false, false, false
	for _, s := range bucket {
		d, l := strings.ContainsAny(s.token, "0123456789"), !isDigits(s.token)
		if !l {
			digits = append(digits, s)
		}
		sameWidth = sameWidth && len(s.token) == width
		hasDigit, hasLetter, mixed = hasDigit || d, hasLetter || l, mixed || d && l
	}
	if len(digits) == len(bucket) {
		return "decimal", bucket
	}
	if sameWidth && (mixed || width == 1 && hasDigit && hasLetter) {
		return "hex", bucket
	}
	return "decimal", digits
}

// sortSeries orders members by suffix value. Decimal suffixes compare
// numerically so 2 precedes 10; hex suffixes share a width and date
// suffixes share a layout, so both compare as lowercase text.
func sortSeries(rule string, members []seriesName) {
	sort.Slice(members, func(i, j int) bool {
		a, b := members[i].token, members[j].token
		if rule == "decimal" {
			ta, tb := strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
			if len(ta) != len(tb) {
				return len(ta) < len(tb)
			}
			if ta != tb {
				return ta < tb
			}
		} else if la, lb := strings.ToLower(a), strings.ToLower(b); la != lb {
			return la < lb
		}
		if len(a) != len(b) {
			return len(a) < len(b)
		}
		return members[i].obj.Name < members[j].obj.Name
	})
}

// validDate reports whether the digits of token hold the given calendar
// fields with plausible values. An empty field list is never a date.
func validDate(token, fields string) bool {
	if fields == "" {
		return false
	}
	digits := make([]byte, 0, len(token))
	for i := 0; i < len(token); i++ {
		if isDigit(token[i]) {
			digits = append(digits, token[i])
		}
	}
	for _, f := range fields {
		spec, ok := dateFields[f]
		if !ok || len(digits) < spec.width {
			return false
		}
		n, _ := strconv.Atoi(string(digits[:spec.width]))
		if n < spec.min || n > spec.max {
			return false
		}
		digits = digits[spec.width:]
	}
	return len(digits) == 0
}

// digitShape replaces every digit with '9': 2024_01 becomes 9999_99.
func digitShape(token string) string {
	b := []byte(token)
	for i, c := range b {
		if isDigit(c) {
			b[i] = '9'
		}
	}
	return string(b)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return s != ""
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i] | 0x20 // ASCII lowercase; digits are unaffected
		if !isDigit(s[i]) && (c < 'a' || c > 'f') {
			return false
		}
	}
	return s != ""
}
