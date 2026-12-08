package server

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPaginationBindings(t *testing.T) {
	objects := []objectInfo{{Type: "table", Name: "a"}, {Type: "table", Name: "b"}}
	_, more, c, e := paginateObjects(objects, map[string]interface{}{"page_size": float64(1)}, "one", "table", "")
	if e != nil || !more || c == "" {
		t.Fatal(more, c, e)
	}
	for _, id := range []string{"two"} {
		if _, _, _, e = paginateObjects(objects, map[string]interface{}{"cursor": c}, id, "table", ""); e == nil {
			t.Fatal("cross instance cursor accepted")
		}
	}
	if _, _, _, e = paginateObjects(objects[:1], map[string]interface{}{"cursor": c}, "one", "table", ""); e == nil {
		t.Fatal("stale cursor accepted")
	}
	for _, v := range []interface{}{float64(0), float64(1001), float64(1.5), "1"} {
		if _, _, _, e = paginateObjects(objects, map[string]interface{}{"page_size": v}, "one", "table", ""); e == nil {
			t.Fatal("bad size accepted", v)
		}
	}
}

// tables builds table records; a "schema.name" argument sets the schema.
func tables(names ...string) []objectInfo {
	out := make([]objectInfo, 0, len(names))
	for _, n := range names {
		o := objectInfo{Type: "table", Name: n}
		if schema, name, ok := strings.Cut(n, "."); ok {
			o.Schema, o.Name = schema, name
		}
		out = append(out, o)
	}
	return out
}

// seq formats every integer in [from, to] with format.
func seq(format string, from, to int) []string {
	out := []string{}
	for i := from; i <= to; i++ {
		out = append(out, fmt.Sprintf(format, i))
	}
	return out
}

// days formats every day of year with layout, a time.Format layout.
func days(year int, prefix, layout string) []string {
	out := []string{}
	for d := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC); d.Year() == year; d = d.AddDate(0, 0, 1) {
		out = append(out, prefix+d.Format(layout))
	}
	return out
}

func join(lists ...[]string) []string {
	out := []string{}
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

// render reduces a listing to comparable strings: plain objects keep their
// qualified name, groups show their name pattern, rule, and member count.
func render(entries []objectInfo) []string {
	out := []string{}
	for _, o := range entries {
		qualifier := ""
		if o.Schema != "" {
			qualifier = o.Schema + "."
		}
		if o.Kind == "table_group" {
			out = append(out, fmt.Sprintf("group %s%s %s %d", qualifier, o.NamePattern, o.Rule, o.MemberCount))
		} else {
			out = append(out, qualifier+o.Name)
		}
	}
	return out
}

func TestGroupTableSeries(t *testing.T) {
	views := []objectInfo{}
	for _, n := range seq("v_%d", 0, 3) {
		views = append(views, objectInfo{Type: "view", Name: n})
	}
	cases := []struct {
		name    string
		objects []objectInfo
		args    map[string]interface{}
		want    []string
	}{
		{"pg_partman v4 monthly beside its parent",
			tables(join([]string{"orders"}, seq("orders_p2024_%02d", 1, 12))...), nil,
			[]string{"orders", "group orders_p{2024_01..2024_12} date 12"}},
		{"pg_partman v5 daily", tables(seq("orders_p202401%02d", 1, 31)...), nil,
			[]string{"group orders_p{20240101..20240131} date 31"}},
		{"pg_partman v4 weekly", tables(seq("ev_p2024w%02d", 1, 52)...), nil,
			[]string{"group ev_p{2024w01..2024w52} date 52"}},
		{"pg_partman v4 quarterly", tables(seq("q_p2024q%d", 1, 4)...), nil,
			[]string{"group q_p{2024q1..2024q4} date 4"}},
		{"pg_partman v4 hourly", tables(seq("m_p2024_01_15_%02d00", 0, 23)...), nil,
			[]string{"group m_p{2024_01_15_0000..2024_01_15_2300} date 24"}},
		{"pg_partman v5 sub-daily", tables(seq("m_p20240115_%02d0000", 0, 23)...), nil,
			[]string{"group m_p{20240115_000000..20240115_230000} date 24"}},
		{"postgres documentation naming", tables(seq("measurement_y2006m%02d", 1, 12)...), nil,
			[]string{"group measurement_{y2006m01..y2006m12} date 12"}},
		{"compact monthly", tables(seq("log_2024%02d", 1, 12)...), nil,
			[]string{"group log_{202401..202412} date 12"}},
		{"compact daily", tables(seq("log_202401%02d", 1, 31)...), nil,
			[]string{"group log_{20240101..20240131} date 31"}},
		{"a year of underscored daily tables", tables(days(2024, "log_", "2006_01_02")...), nil,
			[]string{"group log_{2024_01_01..2024_12_31} date 366"}},
		{"hourly tables with underscores", tables(seq("hit_2024_01_15_%02d", 0, 23)...), nil,
			[]string{"group hit_{2024_01_15_00..2024_01_15_23} date 24"}},
		{"monthly and daily series stay apart",
			tables(join(seq("log_2024%02d", 1, 4), seq("log_202401%02d", 1, 4))...), nil,
			[]string{"group log_{202401..202404} date 4", "group log_{20240101..20240104} date 4"}},
		{"invalid date falls back to a shorter suffix", tables(seq("x_2024_%02d", 13, 16)...), nil,
			[]string{"group x_2024_{13..16} decimal 4"}},
		{"hash partitions with p prefix", tables(seq("orders_p%d", 0, 7)...), nil,
			[]string{"group orders_p{0..7} decimal 8"}},
		{"p and plain suffixes stay apart", tables(join(seq("o_%d", 0, 3), seq("o_p%d", 0, 3))...), nil,
			[]string{"group o_{0..3} decimal 4", "group o_p{0..3} decimal 4"}},
		{"widths merge", tables(seq("t_%d", 0, 15)...), nil,
			[]string{"group t_{0..15} decimal 16"}},
		{"four digit shards", tables(seq("user_%d", 0, 1023)...), nil,
			[]string{"group user_{0..1023} decimal 1024"}},
		{"zero padded shards", tables(seq("user_%04d", 0, 1023)...), nil,
			[]string{"group user_{0000..1023} decimal 1024"}},
		{"years are decimal", tables(seq("log_%d", 2021, 2024)...), nil,
			[]string{"group log_{2021..2024} decimal 4"}},
		{"long ids that are not dates", tables(seq("acct_%d", 100001, 100004)...), nil,
			[]string{"group acct_{100001..100004} decimal 4"}},
		{"two digit hex", tables(seq("h_%02x", 0, 255)...), nil,
			[]string{"group h_{00..ff} hex 256"}},
		{"one digit hex", tables(seq("s_%x", 0, 15)...), nil,
			[]string{"group s_{0..f} hex 16"}},
		{"language codes are not hex", tables("msg_be", "msg_ca", "msg_de", "msg_fa"), nil,
			[]string{"msg_be", "msg_ca", "msg_de", "msg_fa"}},
		{"hex words are not hex", tables("w_beef", "w_cafe", "w_dead", "w_face"), nil,
			[]string{"w_beef", "w_cafe", "w_dead", "w_face"}},
		{"a stray word leaves the decimal series", tables(join(seq("t_%02d", 1, 4), []string{"t_ab"})...), nil,
			[]string{"group t_{01..04} decimal 4", "t_ab"}},
		{"three members are not a series", tables("a_1", "a_2", "a_3"), nil,
			[]string{"a_1", "a_2", "a_3"}},
		{"schemas group separately", tables(join(seq("s1.t_%d", 0, 3), seq("s2.t_%d", 0, 3))...), nil,
			[]string{"group s1.t_{0..3} decimal 4", "group s2.t_{0..3} decimal 4"}},
		{"views are not grouped", views, nil,
			[]string{"v_0", "v_1", "v_2", "v_3"}},
		{"grouping can be disabled", tables(seq("t_%d", 0, 4)...), map[string]interface{}{"group_shards": false},
			[]string{"t_0", "t_1", "t_2", "t_3", "t_4"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.args
			if args == nil {
				args = map[string]interface{}{}
			}
			page, more, _, err := paginateObjects(tc.objects, args, "one", "table", "")
			if err != nil || more {
				t.Fatalf("err=%v more=%v", err, more)
			}
			if got := render(page); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestGroupExpansion(t *testing.T) {
	objects := tables(seq("t_%d", 0, 15)...)
	page, _, _, err := paginateObjects(objects, map[string]interface{}{}, "one", "table", "")
	if err != nil || len(page) != 1 {
		t.Fatalf("listing: %v %v", page, err)
	}
	g := page[0]
	if g.Prefix != "t" || !reflect.DeepEqual(g.Examples, []string{"t_0", "t_1", "t_2"}) || g.GroupID == "" {
		t.Fatalf("group descriptor: %+v", g)
	}

	args := map[string]interface{}{"group_id": g.GroupID, "page_size": float64(10)}
	first, more, next, err := paginateObjects(objects, args, "one", "table", "")
	if err != nil || !more || next == "" {
		t.Fatalf("first page: more=%v next=%q err=%v", more, next, err)
	}
	args["cursor"] = next
	second, more, _, err := paginateObjects(objects, args, "one", "table", "")
	if err != nil || more {
		t.Fatalf("second page: more=%v err=%v", more, err)
	}
	if got, want := render(append(first, second...)), seq("t_%d", 0, 15); !reflect.DeepEqual(got, want) {
		t.Fatalf("members are not in value order:\ngot  %q\nwant %q", got, want)
	}

	// Equal values order by padding, then by name, so examples are stable.
	ties := tables("t_2", "t_1", "t_00", "t_0", "h_1c", "h_0b", "h_0a", "h_0A")
	page, _, _, err = paginateObjects(ties, map[string]interface{}{}, "one", "table", "")
	if err != nil || len(page) != 2 {
		t.Fatalf("ties: %v %v", render(page), err)
	}
	if got := [][]string{page[0].Examples, page[1].Examples}; !reflect.DeepEqual(got, [][]string{{"h_0A", "h_0a", "h_0b"}, {"t_0", "t_00", "t_1"}}) {
		t.Fatalf("tie order: %q", got)
	}

	other, _, _, err := paginateObjects(objects, map[string]interface{}{}, "two", "table", "")
	if err != nil || other[0].GroupID == g.GroupID {
		t.Fatal("group id is not bound to the instance")
	}
	if _, _, _, err = paginateObjects(objects, map[string]interface{}{"group_id": "missing"}, "one", "table", ""); err == nil {
		t.Fatal("unknown group id accepted")
	}

	partman := tables(seq("orders_p2024_%02d", 1, 4)...)
	page, _, _, err = paginateObjects(partman, map[string]interface{}{}, "one", "table", "")
	if err != nil || len(page) != 1 || page[0].Prefix != "orders" {
		t.Fatalf("prefix must be the base name: %+v %v", page, err)
	}
}
