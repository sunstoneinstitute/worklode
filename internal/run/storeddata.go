package run

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// storeWrites are the signs that a line writes stored data, in the ways that
// are usual for SQL, for libraries around it, for key-value stores and for
// files.
var storeWrites = patterns(
	// SQL: two words together in any case, one alone in capitals only.
	`(?i)\b(insert|merge|replace)\s+into\b|\bdelete\s+from\b|\bon\s+(conflict|duplicate\s+key)\b`,
	`(?i)\bupdate\s+[\w."]+(\s+(as\s+)?\w+)?\s+set\b`,
	`\b(INSERT|UPDATE|UPSERT|VALUES|RETURNING|EXCLUDED|TRUNCATE)\b|\bSET\s+\w+\s*=|^\s*SET\b`,
	// Go's database/sql and pgx, and what is built on them.
	`\.(Exec|ExecContext|MustExec|NamedExec|SendBatch|CopyFrom|AutoMigrate)\(`,
	// An ORM: a database, a transaction or a model, and a verb that writes.
	// Where a transaction begins and ends decides what is written at all.
	`(?i)\b(db|tx|gdb|session|cursor|knex|repo|repository|prisma\.\w+|objects)\.(create|insert|save|add|put|set|update|upsert|delete|remove|merge|bulk_|executemany|\$?executeraw|begin|commit|rollback)\w*\(`,
	`(?i)\.(insert|update|replace|delete)_?(one|many)\(|\.(bulk_?write|bulk_create|bulk_update|update_or_create|get_or_create)\(`,
	// sqlc: its methods take the context first.
	`\b(q|qtx|queries)\.(Create|Insert|Add|Set|Put|Save|Update|Upsert|Delete|Remove)\w*\(ctx\b`,
	// Key-value and object stores, and the browser's.
	`(?i)\b(rdb|redis\w*|kv|bucket|bkt|badger|bolt|etcd)\.(set|put|del|incr|expire|hset|hdel|[lr]push|sadd|zadd)\w*\(`,
	`\.(PutObject|DeleteObjects?|CopyObject|PutItem|UpdateItem|DeleteItem|BatchWriteItem)\(`,
	`\b(localStorage|sessionStorage)\.(setItem|removeItem|clear)\(`,
	// Files.
	`\bos\.(WriteFile|Create|OpenFile|Rename|Truncate)\(|\bfs\.(promises\.)?(writeFile|appendFile|rename|truncate)\w*\(`,
	`\b(json|pickle|yaml|toml)\.dump\(|\.to_(csv|parquet|sql|json|pickle)\(|\bopen\([^)]*,\s*["'][wax]`,
	// The names a type's fields have in the store.
	"`[^`]*\\b(db|gorm|bun|bson|dynamodbav|firestore|msgpack|toml|yaml):\"",
)

// storeReads are the signs that a line only reads it.
var storeReads = patterns(
	`\.(QueryRow|QueryContext|QueryRowContext|Queryx|QueryRowx|NamedQuery|StructScan)\(|\.(Query|Scan)\(([^)]|$)`,
	`(?i)\b(db|tx|gdb|session|cursor|knex|repo|repository|prisma\.\w+|objects)\.(select|get|find|first|last|take|where|query|count|pluck|raw|joins|preload|scalars?|fetch|filter|exclude|all|values|aggregate|annotate|\$?queryraw)\w*\(`,
	`\b(q|qtx|queries)\.(Get|List|Find|Count|Search|Load)\w*\(ctx\b`,
	`(?i)\b(rdb|redis\w*|kv|bucket|bkt|badger|bolt|etcd)\.(get|mget|hget|exists|keys|scan|foreach|[lz]range|smembers)\w*\(`,
	`\.(GetObject|HeadObject|ListObjects(V2)?|GetItem|BatchGetItem)\(`,
	`\b(localStorage|sessionStorage)\.getItem\(|\bindexedDB\b`,
	`\bos\.(ReadFile|Open)\(|\bfs\.(promises\.)?(readFile|createReadStream)\w*\(|\bpickle\.load\(|\.read_(csv|parquet|sql|pickle)\(`,
)

// storeParts are signs that fit both: pieces of an SQL statement, since a
// condition also says which rows an UPDATE changes, a call that is given the
// transaction or the database to work with, and one that runs any statement.
var storeParts = patterns(
	`(?i)\bselect\b.*\bfrom\s+[\w(]`,
	`\b(SELECT|FROM|JOIN|LATERAL|HAVING|LIMIT|OFFSET|UNION|DISTINCT|WHERE|AND|OR|EXISTS|CASE|WHEN|THEN|COALESCE|NULLIF)\b`,
	`\b(ORDER|GROUP|PARTITION) BY\b|\bWITH (RECURSIVE )?\w+ AS\b|\bIS (NOT )?NULL\b|\bNOT IN\b|\bON \w+\.\w+\s*=`,
	`[=<>(,]\s*\$\d+\b|\bANY\s*\(\$\d+|::(text|int|bigint|jsonb?|uuid|timestamptz|vector)\b`,
	`\w\((ctx,\s*|context\.\w+\(\),\s*)?(tx|dbtx|db)\s*[,)]`,
	`(?i)\b(db|tx|session|cursor|cur|conn|connection|engine)\.execute\(`,
	// The browser's store under another name, or with its call on another line.
	`\b(localStorage|sessionStorage)\b([^.]|$|\.([^a-z]|$))`,
)

// reSelect is a whole statement that starts with SELECT, with the pieces of code
// put into it.
var reSelect = regexp.MustCompile("`\\s*SELECT\\b[^`]*`(?:\\s*\\+[^`\\n]*\\+\\s*`[^`]*`)*|\"\\s*SELECT\\b[^\"\\n]*\"")

func patterns(ps ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(ps))
	for i, p := range ps {
		out[i] = regexp.MustCompile(p)
	}
	return out
}

func anyMatch(res []*regexp.Regexp, s string) bool {
	return slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(s) })
}

// storedData finds a change to how stored data is written or read
// (WL-REQ-1325), outside tests and documents, and outside comments in Go. A
// comment in SQL counts, since a text that looks like one may end on its line.
// Migrations and .sql files are held by their path already.
//
// It reads changed lines and nothing around them. So it cannot see:
//   - a change to a value before it is stored, or after it is read;
//   - a call to the program's own function that stores or reads something,
//     unless the changed file itself is under Policy.Storage;
//   - a line of a statement without a word it knows, such as a list of
//     columns, or a condition in small letters;
//   - a library or a file format it does not know.
//
// The agent has to state a doubt about those. What may be a write is held as
// one, also when ReadsMayMerge is set.
func (p Policy) storedData(fs []changed) string {
	var write, part, read string // the first file with each
	for _, f := range fs {
		if p.isTest(f.Path) || document(f.Path) || p.generated(f, fs) {
			continue
		}
		for _, side := range [][]codeLine{f.plus, f.minus} {
			code := texts(side)
			rest := reSelect.ReplaceAllStringFunc(strings.Join(code, "\n"), func(s string) string {
				if anyMatch(storeWrites, s) {
					return s // it locks rows, or changes them on the way
				}
				read = cmp.Or(read, f.Path)
				return ""
			})
			if part == "" && strings.TrimSpace(strings.Join(code, "")) != "" && matchAny(p.Storage, f.Path) {
				part = f.Path
			}
			for _, l := range strings.Split(rest, "\n") {
				switch {
				case write == "" && anyMatch(storeWrites, l):
					write = f.Path
				case part == "" && anyMatch(storeParts, l):
					part = f.Path
				case read == "" && anyMatch(storeReads, l):
					read = f.Path
				}
			}
		}
	}
	switch {
	case write != "":
		return fmt.Sprintf("It changes how stored data is written in %s.", write)
	case part != "":
		return fmt.Sprintf("It changes how stored data is read or written in %s.", part)
	case read != "" && !p.ReadsMayMerge:
		return fmt.Sprintf("It changes how stored data is read in %s.", read)
	}
	return ""
}
