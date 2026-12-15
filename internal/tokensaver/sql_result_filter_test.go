package tokensaver

import (
	"strings"
	"testing"
)

// psql session output in psql's documented table format (no psql install on
// the capture host; disclosed): the table values and the error payload are the
// data, the repeated command tags and the prompt echo are the noise.
const psqlSessionFixture = "psql (18.0)\n" +
	"Type \"help\" for help.\n" +
	"\n" +
	"demo=> CREATE TABLE users (id serial PRIMARY KEY, name text, email text);\n" +
	"CREATE TABLE\n" +
	"demo=> INSERT INTO users (name, email) VALUES ('alice', 'alice@example.com');\n" +
	"INSERT 0 1\n" +
	"demo=> INSERT INTO users (name, email) VALUES ('bob', 'bob@example.com');\n" +
	"INSERT 0 1\n" +
	"demo=> INSERT INTO users (name, email) VALUES ('carol', 'carol@example.com');\n" +
	"INSERT 0 1\n" +
	"demo=> INSERT INTO users (name, email) VALUES ('dave', 'dave@example.com');\n" +
	"INSERT 0 1\n" +
	"demo=> INSERT INTO users (name, email) VALUES ('erin', 'erin@example.com');\n" +
	"INSERT 0 1\n" +
	"demo=> SELECT * FROM users;\n" +
	" id | name  |      email       \n" +
	"----+-------+-------------------\n" +
	"  1 | alice | alice@example.com\n" +
	"  2 | bob   | bob@example.com\n" +
	"  3 | carol | carol@example.com\n" +
	"  4 | dave  | dave@example.com\n" +
	"  5 | erin  | erin@example.com\n" +
	"(5 rows)\n" +
	"\n" +
	"demo=> SELECT * FROM missing_table;\n" +
	"ERROR:  relation \"missing_table\" does not exist\n" +
	"LINE 1: select * from missing_table;\n" +
	"                ^\n" +
	"demo=> \n"

// psql query failure: the error and its position marker are the payload.
const psqlErrorFixture = "psql (18.0)\n" +
	"Type \"help\" for help.\n" +
	"\n" +
	"demo=> SELECT * FROM users WHERE name = 'alice';\n" +
	" id | name  |      email       \n" +
	"----+-------+-------------------\n" +
	"  1 | alice | alice@example.com\n" +
	"(1 row)\n" +
	"\n" +
	"demo=> SELECT count(*) FROM users WHERE email =;\n" +
	"ERROR:  syntax error at or near \";\"\n" +
	"LINE 1: select count(*) from users where email =;\n" +
	"                                                  ^\n" +
	"demo=> \n"

// mysql CLI session dump in the documented format (modeled; disclosed): the
// welcome banner and the prompt echo are the noise.
const mysqlSessionFixture = "Welcome to the MySQL monitor.  Commands end with ; or \\g.\n" +
	"Your MySQL connection id is 12\n" +
	"Server version: 8.0.36 Homebrew\n" +
	"\n" +
	"Copyright (c) 2000, 2023, Oracle and/or its affiliates.\n" +
	"\n" +
	"Oracle is a registered trademark of Oracle Corporation and/or its affiliates.\n" +
	"Other names may be trademarks of their respective owners.\n" +
	"\n" +
	"Type 'help;' or '\\h' for help. Type '\\c' to clear the current input statement.\n" +
	"\n" +
	"mysql> use demo\n" +
	"Database changed\n" +
	"mysql> INSERT INTO users (name, email) VALUES ('alice', 'alice@example.com');\n" +
	"Query OK, 1 row affected (0.01 sec)\n" +
	"\n" +
	"mysql> INSERT INTO users (name, email) VALUES ('bob', 'bob@example.com');\n" +
	"Query OK, 1 row affected (0.01 sec)\n" +
	"\n" +
	"mysql> SELECT * FROM users;\n" +
	"+----+-------+---------------------+\n" +
	"| id | name  | email               |\n" +
	"+----+-------+---------------------+\n" +
	"|  1 | alice | alice@example.com   |\n" +
	"|  2 | bob   | bob@example.com     |\n" +
	"+----+-------+---------------------+\n" +
	"2 rows in set (0.00 sec)\n" +
	"\n" +
	"mysql> SELECT * FROM missing_table;\n" +
	"ERROR 1146 (42S02) at line 1: Table 'demo.missing_table' doesn't exist\n" +
	"mysql> \n"

func TestSQLResultFilterKeepsTableAndErrorPayload(t *testing.T) {
	got := rtkToolResult(t, "psql demo", psqlSessionFixture)

	for _, want := range []string{
		"CREATE TABLE",
		" id | name  |      email       ",
		"----+-------+-------------------",
		"  1 | alice | alice@example.com",
		"  5 | erin  | erin@example.com",
		"(5 rows)",
		"ERROR:  relation \"missing_table\" does not exist",
		"LINE 1: select * from missing_table;",
		"                ^",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("payload line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{"demo=> INSERT INTO", "demo=> SELECT * FROM users;;", "psql (18.0)", "Type \"help\" for help.", "mysql>"} {
		if strings.Contains(got, noise) {
			t.Fatalf("noise survived: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(psqlSessionFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(psqlSessionFixture), rtkBodyLineCount(got))
	}
}

func TestSQLResultFilterCollapsesRepeatedCommandTags(t *testing.T) {
	got := rtkToolResult(t, "psql demo", psqlSessionFixture)
	if n := strings.Count(got, "INSERT 0 1"); n != 1 {
		t.Fatalf("the five identical INSERT tags did not collapse to one: %d present\ngot:\n%s", n, got)
	}
}

// A failing query keeps the error and its position marker verbatim.
func TestSQLResultFilterKeepsQueryError(t *testing.T) {
	got := rtkToolResult(t, "psql demo", psqlErrorFixture)
	for _, want := range []string{
		"ERROR:  syntax error at or near \";\"",
		"LINE 1: select count(*) from users where email =;",
		"                                                  ^",
		"  1 | alice | alice@example.com",
		"(1 row)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("payload line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
}

// mysql's banner and prompt echo are the noise; the table and the error stay.
func TestSQLResultFilterMySQLKeepsTableAndError(t *testing.T) {
	got := rtkToolResult(t, "mysql demo", mysqlSessionFixture)

	for _, want := range []string{
		"| id | name  | email               |",
		"|  1 | alice | alice@example.com   |",
		"|  2 | bob   | bob@example.com     |",
		"+----+-------+---------------------+",
		"2 rows in set (0.00 sec)",
		"ERROR 1146 (42S02) at line 1: Table 'demo.missing_table' doesn't exist",
		"Query OK, 1 row affected (0.01 sec)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("payload line was mangled or dropped:\nwant: %q\ngot:\n%s", want, got)
		}
	}
	for _, noise := range []string{"Welcome to the MySQL monitor", "Your MySQL connection id", "Server version:", "Copyright (c) 2000", "Oracle is a registered trademark", "mysql> SELECT"} {
		if strings.Contains(got, noise) {
			t.Fatalf("noise survived: %q\ngot:\n%s", noise, got)
		}
	}
	if rtkBodyLineCount(got) >= rtkBodyLineCount(mysqlSessionFixture) {
		t.Fatalf("the filter did not shrink the body: %d lines in, %d lines out",
			rtkBodyLineCount(mysqlSessionFixture), rtkBodyLineCount(got))
	}
}

// Database-driven output under an unclaimed command is never filtered.
func TestSQLResultFilterNoOpOnUnrelatedContent(t *testing.T) {
	in := "release notes:\n"
	for i := range 16 {
		in += "- item " + itoa(i) + ": shipped\n"
	}
	in += "all items green\n"
	got := rtkToolResult(t, "cat RELEASE.md", in)
	if got != in {
		t.Fatalf("unrelated content was rewritten.\ninput:\n%s\noutput:\n%s", in, got)
	}
}
