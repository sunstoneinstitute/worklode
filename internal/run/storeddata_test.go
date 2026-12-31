package run

import (
	"strings"
	"testing"
)

func TestStoredData(t *testing.T) {
	const written, unclear, read = "stored data is written", "stored data is read or written", "stored data is read in"
	for _, tt := range []struct {
		name string
		file DiffFile
		want string // part of the reason; empty when the run may merge
	}{
		// SQL that writes.
		{"insert", file("a/x.go", "+	`INSERT INTO orders (id)", "+	 VALUES ($1)`, id)"), written},
		{"insert in small letters", file("a/x.py", "+    \"insert into orders values (1)\""), written},
		{"update", file("a/x.go", "+	`UPDATE orders o SET total = $1`"), written},
		{"only the new value", file("a/x.go", "-	   SET total = $1", "+	   SET total = $1, seen = now()"), written},
		{"delete that is taken away", file("a/x.go", "-	`DELETE FROM orders WHERE id = $1`"), written},
		{"what to do on a conflict", file("a/x.go", "+	ON CONFLICT (id) DO NOTHING"), written},
		{"a select that locks", file("a/x.go", "+	`SELECT id FROM orders WHERE id = $1 FOR UPDATE`"), written},
		{"a call that runs a statement", file("a/x.go", "+	_, err := tx.Exec(moveOrders, id)"), written},
		{"where a transaction ends", file("a/x.go", "-	tx.Rollback()", "+	defer tx.Rollback()"), written},

		// SQL that reads.
		{"a whole select", file("a/x.go", "+	`SELECT id, total", "+	   FROM orders", "+	  WHERE id = $1`"), read},
		{"a whole select with code in it", file("a/x.go", "+	`SELECT id FROM orders WHERE `+open+` AND id = $1`"), read},
		{"a select on one line", file("a/x.go", "+	n := count(\"SELECT count(*) FROM orders WHERE open\")"), read},
		{"a query and its columns", file("a/x.go", "+	err := db.QueryRowContext(ctx, find, id).Scan(&total)"), read},
		{"columns that are scanned", file("a/x.go", "-	rows.Scan(&id)", "+	rows.Scan(&id, &total)"), read},

		// SQL that may do either.
		{"a condition alone", file("a/x.go", "+	  AND deleted_at IS NULL"), unclear},
		{"the end of a select, and a condition elsewhere", file("a/x.go", "+	`SELECT 1 FROM orders`", "+	  WHERE id = $1`"), unclear},
		{"a select inside something", file("a/x.go", "+	  (SELECT max(id) FROM orders)"), unclear},
		{"a helper that gets the transaction", file("a/x.go", "+	return store.CloseOrder(tx, now, id)"), unclear},
		{"a helper that gets a context and the transaction", file("a/x.go", "+	return closeOrder(ctx, tx, id)"), unclear},

		{"a statement that is not shown, in Python", file("a/x.py", "+    cursor.execute(q, (id,))"), unclear},
		{"a select in Python", file("a/x.py", "+    db.execute(\"SELECT id FROM orders\")"), unclear},

		// Other libraries and stores.
		{"sqlc writes", file("a/x.go", "+	o, err := q.CreateOrder(ctx, arg)"), written},
		{"sqlc reads", file("a/x.go", "+	o, err := q.GetOrder(ctx, id)"), read},
		{"gorm writes", file("a/x.go", "+	db.Save(&order)"), written},
		{"gorm reads", file("a/x.go", "+	db.Where(\"id = ?\", id).First(&order)"), read},
		{"django writes", file("a/x.py", "+    Order.objects.create(total=1)"), written},
		{"django reads", file("a/x.py", "+    Order.objects.filter(total=1)"), read},
		{"prisma writes", file("a/x.ts", "+  await prisma.order.upsert({"), written},
		{"prisma reads", file("a/x.ts", "+  await prisma.order.findMany()"), read},
		{"mongo", file("a/x.ts", "+  await orders.insertOne(o)"), written},
		{"redis writes", file("a/x.go", "+	rdb.Set(ctx, key, v, 0)"), written},
		{"redis reads", file("a/x.go", "+	rdb.Get(ctx, key)"), read},
		{"an object store", file("a/x.go", "+	s.client.PutObject(ctx, in)"), written},
		{"the browser's store", file("a/x.ts", "+  localStorage.setItem(KEY, v)"), written},
		{"the browser's store, read", file("a/x.ts", "+  const v = localStorage.getItem(KEY)"), read},
		{"a file", file("a/x.go", "+	return os.WriteFile(path, b, 0o644)"), written},
		{"a file, read", file("a/x.go", "+	b, err := os.ReadFile(path)"), read},
		{"a field's name in a file", file("a/x.go", "-	Total int `yaml:\"total\"`", "+	Total int `yaml:\"sum\"`"), written},

		// Neither.
		{"a comment", file("a/x.go", "+	// INSERT INTO orders would be slower, WHERE it matters."), ""},
		{"a comment in SQL, which may end on its line", file("a/x.go", "+	  -- SELECT would lock here"), unclear},
		{"a comment between stars", file("a/x.go", "+	/* INSERT INTO orders */"), ""},
		{"code after a comment", file("a/x.go", "+	/**/ tx.Exec(q)"), written},
		{"code after two comments", file("a/x.go", "+	/* a */ /* b */ tx.Exec(q)"), written},
		{"a pointer that is set", file("a/x.go", "+* p = db.Save(o)"), written},
		{"a private field that is set", file("a/x.ts", "+  #x = localStorage.setItem(\"a\", b)"), written},
		{"code after a count", file("a/x.ts", "+  --i; localStorage.setItem(\"a\", b)"), written},
		{"code after a strange end of a line", file("a/x.ts", "+  // x\u2028localStorage.setItem(\"a\", b)"), written},
		{"a tag after a comment", file("a/x.templ", "+	<!-- x --> { tx.Exec(q) }"), written},
		{"code in a text that looks like a comment", file("a/x.tsx", "+  // {localStorage.setItem(\"a\", b)}"), written},
		{"code after a string that looks like a comment", file("a/x.go", "+-- all` + save(tx.Exec(q)) + `"), written},
		{"code after a string between stars", edited("a/x.go", "package x\n\nvar q = `\n`\n", "package x\n\nvar q = `\n/* all` + save(tx.Exec(q)) + ` */\n`\n"), written},
		{"code after a string in Python", file("a/x.py", "+# all\"\"\" + str(db.execute(q))"), unclear},
		{"a comment in Python, which nothing here can tell from code", file("a/x.py", "+# INSERT INTO orders"), written},
		{"a folder for tests that code may import", file("a/fixtures/x.go", "+	`INSERT INTO orders VALUES (1)`"), written},
		{"a helper named after tests", file("a/testhelpers.go", "+	`INSERT INTO orders VALUES (1)`"), written},
		{"a test", file("a/x_test.go", "+	`INSERT INTO orders VALUES (1)`"), ""},
		{"a document", file("docs/x.md", "+`SELECT * FROM orders`"), ""},
		{"an import", file("a/x.ts", "+import { Select } from \"./select\""), ""},
		{"the parameters of a URL", file("a/x.go", "+	q := r.URL.Query()", "+	q.Set(\"since\", since)", "+	v := q.Get(\"page\")"), ""},
		{"a scanner", file("a/x.go", "+	for sc.Scan() {"), ""},
		{"an HTTP method", file("a/x.ts", "+  method: \"DELETE\","), ""},
		{"a regular expression", file("a/x.ts", "+  re.exec(line); s.replace(re, \"$1\")"), ""},
		{"words", file("a/x.go", "+	return errors.New(\"select a task, or update the plan and set its owner\")"), ""},
		{"a map", file("a/x.go", "+	seen.Delete(key)"), ""},

		// What the comment of storedData says it cannot see.
		{"a value before it is stored", file("a/x.go", "+	order.State = \"done\""), ""},
		{"its own function", file("a/x.go", "+	orders, err := s.st.ListOrders(ctx)"), ""},
		{"a list of columns", file("a/x.go", "+	       o.id, o.total, o.owner,"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := Diff{Files: []DiffFile{tt.file}}
			got := ReviewReason(d)
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("reason = %q, want %q", got, tt.want)
			}
			p := DefaultPolicy()
			p.ReadsMayMerge = true
			want := got
			if tt.want == read && isPython(tt.file.Path) {
				want = "It changes a/x.py, and the rules cannot tell what a file of this kind does."
			} else if tt.want == read {
				want = ""
			}
			if got := p.ReviewReason(d); got != want {
				t.Errorf("with reads allowed: reason = %q, want %q", got, want)
			}
		})
	}
}

// A write is named before a read, whichever file comes first.
func TestStoredDataNamesTheWrite(t *testing.T) {
	d := Diff{Files: []DiffFile{file("a/read.go", "+	rows.Scan(&id)"), file("b/part.go", "+	WHERE id = $1"), file("c/write.go", "+	tx.Exec(q)")}}
	if got, want := ReviewReason(d), "It changes how stored data is written in c/write.go."; got != want {
		t.Errorf("reason = %q, want %q", got, want)
	}
}
