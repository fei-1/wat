package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestSQLTokens(t *testing.T) {
	tokens, s, err := parseSQL("\tSeLeCt _ID, Name2\nFROM People WhErE Name2<>'小明''A;'; ")
	if err != nil {
		t.Fatal(err)
	}
	wantTokens := []Token{
		{"keyword", "SeLeCt"}, {"ident", "_ID"}, {"punct", ","}, {"ident", "Name2"},
		{"keyword", "FROM"}, {"ident", "People"}, {"keyword", "WhErE"}, {"ident", "Name2"},
		{"op", "<>"}, {"text", "'小明''A;'"}, {"punct", ";"},
	}
	if !reflect.DeepEqual(tokens, wantTokens) {
		t.Errorf("原始词素不符：%#v", tokens)
	}
	want := Statement{
		Kind: "SELECT", Table: "people", Fields: []string{"_id", "name2"},
		Where: &Predicate{Field: "name2", Op: "!=", Value: "小明'A;"},
	}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("规范化结果不符：%#v，条件：%#v", s, s.Where)
	}
}

func TestSQLStatements(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  Statement
	}{
		{"create table T (ID int)", Statement{
			Kind: "CREATE", Table: "t", Columns: []Column{{"id", "INT"}},
		}},
		{"CREATE TABLE _T2 (Num INT PrImArY Key, Name Text, Age int);", Statement{
			Kind: "CREATE", Table: "_t2", Columns: []Column{{"num", "INT"}, {"name", "TEXT"}, {"age", "INT"}},
		}},
		{"insert into T values (-2147483648,'中文',0),(2147483647,'O''Brien',-3);", Statement{
			Kind: "INSERT", Table: "t", Values: [][]any{
				{int64(-2147483648), "中文", int64(0)}, {int64(2147483647), "O'Brien", int64(-3)},
			},
		}},
		// 行宽和表结构的匹配由执行层检查。
		{"INSERT INTO t VALUES (1),('', '''', 'a,b', 'x;y', '5', '6', '7')", Statement{
			Kind: "INSERT", Table: "t", Values: [][]any{{int64(1)}, {"", "'", "a,b", "x;y", "5", "6", "7"}},
		}},
		{"SELECT * FROM T", Statement{Kind: "SELECT", Table: "t", Fields: []string{"*"}}},
		{"Update T SET Name='O''Brien', age=-1 WHERE ID<>2;", Statement{
			Kind: "UPDATE", Table: "t", Set: []Assignment{{"name", "O'Brien"}, {"age", int64(-1)}},
			Where: &Predicate{"id", "!=", int64(2)},
		}},
		{"delete from T where name='叶青'", Statement{
			Kind: "DELETE", Table: "t", Where: &Predicate{"name", "=", "叶青"},
		}},
		{"DELETE FROM t", Statement{Kind: "DELETE", Table: "t"}},
		{"SELECT set, update FROM delete", Statement{Kind: "SELECT", Table: "delete", Fields: []string{"set", "update"}}},
	} {
		_, got, err := parseSQL(tc.input)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q：得到 %#v，错误 %v，期望 %#v", tc.input, got, err, tc.want)
		}
	}
}

func TestSQLComparisons(t *testing.T) {
	for _, op := range []string{"=", "!=", "<>", ">", ">=", "<", "<="} {
		tokens, s, err := parseSQL("select * from t where ID" + op + "-0002")
		if err != nil {
			t.Fatalf("比较符 %s：%v", op, err)
		}
		if tokens[len(tokens)-1] != (Token{"int", "-0002"}) {
			t.Errorf("整数词素未保留：%v", tokens)
		}
		want := op
		if op == "<>" {
			want = "!="
		}
		if !reflect.DeepEqual(s.Where, &Predicate{"id", want, int64(-2)}) {
			t.Errorf("比较符 %s 的条件不符：%#v", op, s.Where)
		}
	}
}

func TestSQLLimits(t *testing.T) {
	name := strings.Repeat("A", 32)
	_, s, err := parseSQL("CREATE TABLE " + name + " (a INT,b INT,c INT,d INT,e TEXT,f TEXT)")
	if err != nil || len(s.Columns) != 6 || s.Table != strings.ToLower(name) {
		t.Fatalf("32 字节表名、6 列应合法：%#v，%v", s, err)
	}
	_, s, err = parseSQL("INSERT INTO t VALUES " + strings.Repeat("(1),", 15) + "(1)")
	if err != nil || len(s.Values) != 16 {
		t.Fatalf("16 行应合法：%#v，%v", s, err)
	}
}

func TestSQLColumnErrors(t *testing.T) {
	for _, tc := range []struct{ input, prefix string }{
		{"CREATE TABLE t (a INT,A TEXT)", "第 8 个词：列名重复"},
		{"CREATE TABLE t (id INT,x INT PRIMARY KEY)", "第 10 个词：只有首列"},
	} {
		_, _, err := parseSQL(tc.input)
		if err == nil || !strings.HasPrefix(err.Error(), tc.prefix) {
			t.Errorf("%q 的错误定位不符：%v", tc.input, err)
		}
	}
}

func TestSQLInvalid(t *testing.T) {
	for _, input := range []string{
		"", " \n", ";", "DROP TABLE t", "SELECT * FROM t;;", "SELECT * FROM t; SELECT * FROM u",
		"SELECT * FROM 2t", "SELECT 列 FROM t", "SELECT a-b FROM t", "SELECT * FROM t@",
		"SELECT " + strings.Repeat("a", 33) + " FROM t",
		"CREATE TABLE t ()", "CREATE TABLE t (id TEXT)",
		"CREATE TABLE t (a INT,b INT,c INT,d INT,e INT,f INT,g INT)",
		"CREATE TABLE t (id INT PRIMARY)",
		"CREATE TABLE t (id INT PRIMARY KEY PRIMARY KEY)", "CREATE TABLE t (id INT,)",
		"CREATE TABLE t (id INT,x FLOAT)", "CREATE TABLE t (id INT",
		"INSERT INTO t (a) VALUES (1)", "INSERT INTO t VALUES", "INSERT INTO t VALUES ()",
		"INSERT INTO t VALUES " + strings.Repeat("(1),", 16) + "(1)",
		"INSERT INTO t VALUES (1,)", "INSERT INTO t VALUES (1),", "INSERT INTO t VALUES (1 2)",
		"INSERT INTO t VALUES ('未闭合)", "INSERT INTO t VALUES ('a'')", `INSERT INTO t VALUES ("a")`,
		"INSERT INTO t VALUES (2147483648)", "INSERT INTO t VALUES (-2147483649)",
		"INSERT INTO t VALUES (1.5)", "INSERT INTO t VALUES (NULL)", "INSERT INTO t VALUES (- 1)",
		"SELECT FROM t", "SELECT *,a FROM t", "SELECT a, FROM t", "SELECT * FROM",
		"SELECT * FROM t WHERE", "SELECT * FROM t WHERE a", "SELECT * FROM t WHERE a=",
		"SELECT * FROM t WHERE a==1", "SELECT * FROM t WHERE a=b", "SELECT * FROM t WHERE a=2147483648",
		"SELECT * FROM t WHERE a=1 AND b=2", "SELECT * FROM t WHERE a='x' extra",
		"UPDATE t", "UPDATE t SET", "UPDATE t x=1", "UPDATE t SET k=1,K=2", "UPDATE t SET a=2,",
		"UPDATE t SET a>1", "UPDATE t SET x=y", "UPDATE t SET x=1 WHERE", "UPDATE t SET x=1; DELETE FROM t",
		"DELETE t", "DELETE FROM", "DELETE * FROM t", "DELETE FROM t WHERE id", "DELETE FROM t WHERE age=3 extra",
	} {
		if _, _, err := parseSQL(input); err == nil {
			t.Errorf("错误接受了 %q", input)
		}
	}
}
