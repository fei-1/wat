package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type Token struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type Statement struct {
	Kind    string       `json:"kind"`
	Table   string       `json:"table"`
	Columns []Column     `json:"columns,omitempty"`
	Fields  []string     `json:"fields,omitempty"`
	Values  [][]any      `json:"values,omitempty"`
	Set     []Assignment `json:"set,omitempty"`
	Where   *Predicate   `json:"where,omitempty"`
}

type Assignment struct {
	Field string `json:"field"`
	Value any    `json:"value"`
}

type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type Predicate struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value any    `json:"value"`
}

// 每次只匹配开头，避免跳过非法字符。文本内的两个单引号属于同一个词素。
var sqlTokenRules = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"ident", regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*`)},
	{"int", regexp.MustCompile(`^-?[0-9]+`)},
	{"text", regexp.MustCompile(`^'([^']|'')*'`)},
	{"op", regexp.MustCompile(`^(<>|!=|>=|<=|[=<>])`)},
	{"punct", regexp.MustCompile(`^[(),;*]`)},
}

func lexSQL(input string) ([]Token, error) {
	var tokens []Token
	for {
		input = strings.TrimLeftFunc(input, unicode.IsSpace)
		if input == "" {
			return tokens, nil
		}
		var tok Token
		for _, rule := range sqlTokenRules {
			if text := rule.re.FindString(input); text != "" {
				tok = Token{Kind: rule.kind, Text: text}
				break
			}
		}
		switch tok.Kind {
		case "":
			if input[0] == '\'' {
				return tokens, fmt.Errorf("文本的单引号未闭合")
			}
			return tokens, fmt.Errorf("无法识别的字符 %.1q", input)
		case "ident":
			if len(tok.Text) > 32 {
				return tokens, fmt.Errorf("标识符不能超过 32 字节")
			}
			switch strings.ToUpper(tok.Text) {
			case "CREATE", "TABLE", "INT", "TEXT", "PRIMARY", "KEY",
				"INSERT", "INTO", "VALUES", "SELECT", "FROM", "WHERE", "UPDATE", "SET", "DELETE":
				tok.Kind = "keyword"
			}
		}
		tokens = append(tokens, tok)
		input = input[len(tok.Text):]
	}
}

// 保留原始词素供展示，仅在构造 Statement 时规范化。
func parseSQL(input string) ([]Token, Statement, error) {
	tokens, err := lexSQL(input)
	if err != nil {
		return tokens, Statement{}, err
	}
	p := sqlParser{tokens: tokens}
	var s Statement
	switch {
	case p.match("CREATE"):
		s.Kind = "CREATE"
		p.expect("TABLE")
		s.Table = p.ident()
		s.Columns = p.columns()
	case p.match("INSERT"):
		s.Kind = "INSERT"
		p.expect("INTO")
		s.Table = p.ident()
		p.expect("VALUES")
		s.Values = p.rows()
	case p.match("SELECT"):
		s.Kind = "SELECT"
		if p.match("*") {
			s.Fields = []string{"*"}
		} else {
			s.Fields = []string{p.ident()}
			for p.match(",") {
				s.Fields = append(s.Fields, p.ident())
			}
		}
		p.expect("FROM")
		s.Table = p.ident()
	case p.match("UPDATE"):
		s.Kind = "UPDATE"
		s.Table = p.ident()
		p.expect("SET")
		seen := make(map[string]bool)
		for p.err == nil {
			field := p.ident()
			if seen[field] {
				p.failAt(p.pos-1, "重复赋值："+field)
				break
			}
			seen[field] = true
			p.expect("=")
			s.Set = append(s.Set, Assignment{Field: field, Value: p.literal()})
			if !p.match(",") {
				break
			}
		}
	case p.match("DELETE"):
		s.Kind = "DELETE"
		p.expect("FROM")
		s.Table = p.ident()
	default:
		p.fail("需要 CREATE、INSERT、SELECT、UPDATE 或 DELETE 语句")
	}
	if (s.Kind == "SELECT" || s.Kind == "UPDATE" || s.Kind == "DELETE") && p.match("WHERE") {
		field := p.ident()
		op := p.take("op", "比较运算符")
		if op == "<>" {
			op = "!="
		}
		s.Where = &Predicate{Field: field, Op: op, Value: p.literal()}
	}
	p.match(";")
	if p.pos != len(tokens) {
		p.fail("语句末尾有多余内容，只允许一条 SQL 语句")
	}
	if p.err != nil {
		return tokens, Statement{}, p.err
	}
	return tokens, s, nil
}

// 只记录第一个错误，出错后停止消费词素，避免后续检查覆盖真正的原因。
type sqlParser struct {
	tokens []Token
	pos    int
	err    error
}

func (p *sqlParser) fail(msg string) {
	p.failAt(p.pos, msg)
}

func (p *sqlParser) failAt(pos int, msg string) {
	if p.err == nil {
		p.err = fmt.Errorf("第 %d 个词：%s", pos+1, msg)
	}
}

func (p *sqlParser) peek() Token {
	if p.err != nil || p.pos == len(p.tokens) {
		return Token{}
	}
	return p.tokens[p.pos]
}

func (p *sqlParser) match(text string) bool {
	if !strings.EqualFold(p.peek().Text, text) {
		return false
	}
	p.pos++
	return true
}

func (p *sqlParser) expect(text string) {
	if !p.match(text) {
		p.fail("需要 " + text)
	}
}

func (p *sqlParser) take(kind, desc string) string {
	tok := p.peek()
	if tok.Kind != kind {
		p.fail("需要" + desc)
		return ""
	}
	p.pos++
	return tok.Text
}

func (p *sqlParser) ident() string {
	// 旧版允许这三个词作为表名或列名，在标识符位置仍兼容已有表。
	switch name := strings.ToLower(p.peek().Text); name {
	case "update", "delete", "set":
		p.pos++
		return name
	}
	return strings.ToLower(p.take("ident", "标识符"))
}

func (p *sqlParser) literal() any {
	tok := p.peek()
	switch tok.Kind {
	case "int":
		// ParseInt 的位数只约束范围，返回值仍是 int64。
		n, err := strconv.ParseInt(tok.Text, 10, 32)
		if err != nil {
			p.fail("整数超出有符号 32 位范围")
			return nil
		}
		p.pos++
		return n
	case "text":
		p.pos++
		return strings.ReplaceAll(tok.Text[1:len(tok.Text)-1], "''", "'")
	default:
		p.fail("需要整数或单引号文本")
		return nil
	}
}

func (p *sqlParser) columns() []Column {
	p.expect("(")
	var cols []Column
	seen := make(map[string]bool)
	for p.err == nil {
		if len(cols) == 6 {
			p.fail("建表最多允许 6 列")
			break
		}
		name := p.ident()
		if seen[name] {
			p.failAt(p.pos-1, "列名重复："+name)
			break
		}
		seen[name] = true
		typ := strings.ToUpper(p.peek().Text)
		if typ != "INT" && typ != "TEXT" {
			p.fail("列类型必须是 INT 或 TEXT")
			break
		}
		// 首列即主键，是否显式写出 PRIMARY KEY 不影响列定义。
		if len(cols) == 0 && typ != "INT" {
			p.fail("首列必须是 INT 主键")
			break
		}
		p.pos++
		if p.match("PRIMARY") {
			if len(cols) != 0 {
				p.failAt(p.pos-1, "只有首列可以声明 PRIMARY KEY")
				break
			}
			p.expect("KEY")
		}
		cols = append(cols, Column{Name: name, Type: typ})
		if !p.match(",") {
			break
		}
	}
	p.expect(")")
	return cols
}

func (p *sqlParser) rows() [][]any {
	var rows [][]any
	for p.err == nil {
		if len(rows) == 16 {
			p.fail("每次最多插入 16 行")
			break
		}
		p.expect("(")
		row := []any{p.literal()}
		for p.match(",") {
			row = append(row, p.literal())
		}
		p.expect(")")
		rows = append(rows, row)
		if !p.match(",") {
			break
		}
	}
	return rows
}
