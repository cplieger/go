package lognames

import (
	"cmp"
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// logger is what a logger is called, as a variable, a field, a function or a type.
var logger = regexp.MustCompile(`^(slog|log|logger)$|(^|[a-z])(Log|Logger)$`)

// at is where the message stands among the arguments of slog's calls.
var at = map[string]int{
	"Debug": 0, "Info": 0, "Warn": 0, "Error": 0,
	"DebugContext": 1, "InfoContext": 1, "WarnContext": 1, "ErrorContext": 1,
	"Log": 2, "LogAttrs": 2,
}

// folder is one package.
type folder struct {
	*program
	// fields are the structs of the package with a field of the name, each with its type.
	fields map[string][]owner
	// embeds are the structs of the package, each with the types that it embeds.
	embeds map[string][]string
	// aliases are the packages that a file imports under another name.
	aliases map[string]string
	// locals are the constants of each function.
	locals map[*ast.BlockStmt]map[string]ast.Expr
	// variables are the types of those that name one: var x T, or x := &T{}.
	variables map[string][]string
	// copies are the fields that a variable of the name is given, as in x := s.log.
	copies map[string][]string
	// called says how a function without a name of its own is called.
	called map[*ast.FuncLit]helper
	// passes are the helpers that hand a parameter on as the message of a line, true once
	// they are followed.
	passes map[helper]bool
	// methods are the types that have a method of the name.
	methods map[string][]string
	of      string
	files   []*ast.File
}

// helper is a function, with the place of the parameter that it hands on.
type helper struct {
	name string
	// on is the type it is a method of, "" for a function, and anything for one that is kept
	// in a field.
	on string
	at int
}

const anything = "*"

// limited is slogx's logger for lines that come often. Its Log has slog's arguments behind
// others of its own.
const limited = "Limited"

// scope is a function that a call stands in.
type scope struct {
	typ  *ast.FuncType
	recv *ast.FieldList
	body *ast.BlockStmt
	name string
	on   string
}

// collect keeps what the calls of the package are judged by.
func (f *folder) collect(file *ast.File) {
	f.files = append(f.files, file)
	f.keepTop(file)
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GenDecl:
			f.keepNames(x)
		case *ast.TypeSpec:
			f.keepType(x)
		case *ast.FuncDecl:
			if on := receiver(x.Recv); on != "" {
				f.methods[x.Name.Name] = append(f.methods[x.Name.Name], on)
			}
			f.keepLocals(x.Body)
		case *ast.FuncLit:
			f.keepLocals(x.Body)
		case *ast.AssignStmt:
			for i, to := range x.Lhs {
				if i < len(x.Rhs) {
					f.keepValue(to, x.Rhs[i])
				}
			}
		}
		return true
	})
}

// keepTop keeps the constants of the package, and the packages under another name.
func (f *folder) keepTop(file *ast.File) {
	for _, i := range file.Imports {
		if i.Name != nil {
			from, _ := literal(i.Path)
			f.aliases[i.Name.Name] = path.Base(from)
		}
	}
	for _, d := range file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
			constants(g, func(name string, value ast.Expr) { f.constants[f.of+"."+name] = constant{of: f, value: value} })
		}
	}
}

func (f *folder) keepType(t *ast.TypeSpec) {
	of := t.Name.Name
	f.strings[of] = f.strings[of] || typeName(t.Type) == "string"
	s, ok := t.Type.(*ast.StructType)
	if !ok {
		return
	}
	embeds := f.embeds[of]
	for _, field := range s.Fields.List {
		typ := typeName(field.Type)
		if field.Names == nil {
			embeds = append(embeds, typ)
			f.keepField(typ, owner{of, typ})
		}
		for _, n := range field.Names {
			f.keepField(n.Name, owner{of, typ})
		}
	}
	f.embeds[of] = embeds
}

func (f *folder) keepField(name string, o owner) {
	f.fields[name] = append(f.fields[name], o)
	f.owners[name] = append(f.owners[name], o)
}

func (f *folder) keepNames(d *ast.GenDecl) {
	for _, s := range d.Specs {
		v, ok := s.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, n := range v.Names {
			switch {
			case d.Tok == token.CONST:
			case v.Type != nil:
				f.variables[n.Name] = append(f.variables[n.Name], typeName(v.Type))
			case i < len(v.Values):
				f.keepValue(n, v.Values[i])
			}
		}
	}
}

// keepLocals keeps the constants of a function, which hide those of the package.
func (f *folder) keepLocals(body *ast.BlockStmt) {
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if g, ok := n.(*ast.GenDecl); ok && g.Tok == token.CONST {
			constants(g, func(name string, value ast.Expr) {
				if f.locals[body] == nil {
					f.locals[body] = map[string]ast.Expr{}
				}
				f.locals[body][name] = value
			})
		}
		return true
	})
}

func constants(g *ast.GenDecl, do func(name string, value ast.Expr)) {
	for _, s := range g.Specs {
		if v, ok := s.(*ast.ValueSpec); ok {
			for i, n := range v.Names {
				if i < len(v.Values) {
					do(n.Name, v.Values[i])
				}
			}
		}
	}
}

// keepValue keeps how a function literal is called, and the type of a composite one.
func (f *folder) keepValue(to, value ast.Expr) {
	if ref, ok := value.(*ast.UnaryExpr); ok && ref.Op == token.AND {
		value = ref.X
	}
	switch x := value.(type) {
	case *ast.SelectorExpr:
		if id, ok := to.(*ast.Ident); ok {
			f.copies[id.Name] = append(f.copies[id.Name], x.Sel.Name)
		}
	case *ast.CompositeLit:
		if id, ok := to.(*ast.Ident); ok {
			f.variables[id.Name] = append(f.variables[id.Name], typeName(x.Type))
		}
	case *ast.CallExpr:
		if id, ok := to.(*ast.Ident); ok && typeName(x.Fun) == "New"+limited {
			f.variables[id.Name] = append(f.variables[id.Name], limited)
		}
	case *ast.FuncLit:
		switch to := to.(type) {
		case *ast.Ident:
			f.called[x] = helper{name: to.Name}
		case *ast.SelectorExpr:
			f.called[x] = helper{name: to.Sel.Name, on: anything}
		}
	}
}

// check judges the calls that are a log line by themselves.
func (f *folder) check() {
	f.each(func(in []scope, n ast.Node) {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return
		}
		fun, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		i, ok := f.place(in, call, fun)
		if !ok {
			return
		}
		f.lines++
		f.message(in, call.Args[i])
		f.detail(in, call)
	})
}

// each calls do for every node of the package, with the functions around it, the outermost
// first.
func (f *folder) each(do func(in []scope, n ast.Node)) {
	for _, file := range f.files {
		var in []scope
		var open []ast.Node
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case nil:
				switch open[len(open)-1].(type) {
				case *ast.FuncDecl, *ast.FuncLit:
					in = in[:len(in)-1]
				}
				open = open[:len(open)-1]
				return true
			case *ast.FuncDecl:
				in = append(in, scope{typ: x.Type, recv: x.Recv, body: x.Body, name: x.Name.Name, on: receiver(x.Recv)})
			case *ast.FuncLit:
				in = append(in, scope{typ: x.Type, body: x.Body, name: f.called[x].name, on: f.called[x].on})
			}
			do(in, n)
			open = append(open, n)
			return true
		})
	}
}

// place is where the message stands among the arguments, when the call is a log line.
func (f *folder) place(in []scope, call *ast.CallExpr, fun *ast.SelectorExpr) (int, bool) {
	i, ok := at[fun.Sel.Name]
	if !ok {
		return 0, false
	}
	if typ, _ := f.methodOf(in, fun); typ == limited {
		i = 4 // after the logger, the level and the key
		return i, len(call.Args) > i
	}
	return i, len(call.Args) > i && f.isLine(in, call, fun, i)
}

// isLine tells a log line from another method of the same name.
func (f *folder) isLine(in []scope, call *ast.CallExpr, fun *ast.SelectorExpr, i int) bool {
	if f.isLogger(in, fun) || strings.HasSuffix(fun.Sel.Name, "Context") || fun.Sel.Name == "LogAttrs" {
		return true
	}
	if _, constant := f.text(in, call.Args[i]); !constant || len(call.Args) == i+1 {
		return false
	}
	_, field := literal(call.Args[i+1])
	return field
}

// isLogger goes by the type where the package says it, and else by the name.
func (f *folder) isLogger(in []scope, fun *ast.SelectorExpr) bool {
	if typ, known := f.typeOf(in, fun.X); known {
		of, _ := f.methodOf(in, fun)
		return logger.MatchString(typ) || logger.MatchString(of)
	}
	found := false
	ast.Inspect(fun.X, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && logger.MatchString(id.Name) {
			found = true
		}
		return !found
	})
	return found
}

// methodOf is the type that the method fun belongs to: that of fun.X, or one that it embeds.
// Of the types of other packages only the methods of a logger are known.
func (f *folder) methodOf(in []scope, fun *ast.SelectorExpr) (string, bool) {
	typ, known := f.typeOf(in, fun.X)
	method := fun.Sel.Name
	_, line := at[method]
	of := f.nearest(typ, func(of string) bool {
		embeds, ours := f.embeds[of]
		ours = ours && !slices.Contains(embeds, of) // but for type Logger struct{ *slog.Logger }
		return slices.Contains(f.methods[method], of) || f.hasField(of, method) ||
			!ours && (of == limited && method == "Log" || line && logger.MatchString(of))
	})
	return cmp.Or(of, typ), known
}

func (f *folder) hasField(of, name string) bool {
	owners := f.owners[name]
	if _, ours := f.embeds[of]; ours {
		owners = f.fields[name] // another package can have a type of the same name
	}
	return slices.ContainsFunc(owners, func(o owner) bool { return o.of == of })
}

// nearest is the first type that has what is asked for: typ itself, then those that it embeds,
// then those that they embed, the order in which Go looks for x.name. It is "" for none.
func (f *folder) nearest(typ string, has func(of string) bool) string {
	seen := map[string]bool{}
	for level := []string{typ}; len(level) > 0; {
		var next []string
		for _, of := range level {
			if has(of) {
				return of
			}
			if !seen[of] {
				seen[of] = true
				next = append(next, f.embeds[of]...)
			}
		}
		level = next
	}
	return ""
}

// typeOf is the type of a parameter, a receiver or a field, where the package names one.
func (f *folder) typeOf(in []scope, e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.Ident:
		if _, _, field := parameter(in, x); field != nil {
			return typeName(field.Type), true
		}
		types := slices.Clone(f.variables[x.Name])
		for _, field := range f.copies[x.Name] {
			for _, o := range f.fields[field] {
				types = append(types, o.typ)
			}
		}
		return only(types)
	case *ast.SelectorExpr:
		owners := f.fields[x.Sel.Name]
		if typ, known := f.typeOf(in, x.X); known {
			of := f.nearest(typ, func(of string) bool { return f.hasField(of, x.Sel.Name) })
			owners = slices.DeleteFunc(slices.Clone(owners), func(o owner) bool { return o.of != of })
		}
		var types []string
		for _, o := range owners {
			types = append(types, o.typ)
		}
		return only(types)
	}
	return "", false
}

// only is the one type among types, when all are the same.
func only(types []string) (string, bool) {
	if len(types) == 0 || types[0] == "" || slices.ContainsFunc(types, func(t string) bool { return t != types[0] }) {
		return "", false
	}
	return types[0], true
}

// message judges e as the message of a line.
func (f *folder) message(in []scope, e ast.Expr) {
	if to, ok := e.(*ast.CallExpr); ok && len(to.Args) == 1 && f.strings[typeName(to.Fun)] {
		e = to.Args[0]
	}
	if h, ok := f.handedOn(in, e); ok {
		note(f.passes, h)
		return
	}
	text, constant := f.text(in, e)
	if t, ok := f.fromTable(in, e); ok && !constant {
		note(f.tables, t)
		return
	}
	switch {
	case !constant:
		f.say(e, "the message is put together while the program runs; what changes belongs into a field")
	case !name.MatchString(text):
		f.say(e, "the message %q is no name like store.export.failed; what it says belongs into the field detail", text)
	default:
		if place := f.fset.Position(e.Pos()).String(); f.names[text] == "" || place < f.names[text] {
			f.names[text] = place
		}
	}
}

// handedOn is the function that has e as a parameter that is a string, when it can be called by
// a name.
func (f *folder) handedOn(in []scope, e ast.Expr) (helper, bool) {
	s, i, field := parameter(in, e)
	if field == nil || s.name == "" || !f.strings[typeName(field.Type)] || i < 0 {
		return helper{}, false
	}
	return helper{name: s.name, on: s.on, at: i}, true
}

// follow looks at the callers of h: each is a log line of its own.
func (f *folder) follow(h helper) {
	f.each(func(in []scope, n ast.Node) {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) <= h.at {
			return
		}
		message := call.Args[h.at]
		if sure, ok := f.calls(in, call.Fun, h); !ok || !sure && !f.isText(in, message) {
			return
		}
		f.message(in, message)
		f.detail(in, call)
	})
}

// calls tells a call of h, and whether it is surely one. Of a method on something whose type
// the package does not say, nobody can tell.
func (f *folder) calls(in []scope, fun ast.Expr, h helper) (sure, ok bool) {
	switch x := fun.(type) {
	case *ast.Ident:
		return true, h.on == "" && x.Name == h.name
	case *ast.SelectorExpr:
		if h.on == "" || x.Sel.Name != h.name {
			return false, false
		}
		if typ, known := f.methodOf(in, x); known {
			return true, h.on == anything || typ == h.on
		}
		// A lower case name is of this package, so its one method is meant.
		only := !ast.IsExported(h.name) && len(f.methods[h.name]) == 1
		return only, h.on == anything || only
	}
	return false, false
}

func (f *folder) isText(in []scope, e ast.Expr) bool {
	_, constant := f.text(in, e)
	_, handed := f.handedOn(in, e)
	return constant || handed
}

// table is a field that is a string, and whose values are the messages of lines.
type table struct{ of, field string }

// fromTable is the field that e reads its message from. The type has to be known, or the only
// one with such a field.
func (f *folder) fromTable(in []scope, e ast.Expr) (table, bool) {
	x, ok := e.(*ast.SelectorExpr)
	if !ok {
		return table{}, false
	}
	var of []string
	for _, o := range f.owners[x.Sel.Name] {
		if f.strings[o.typ] {
			of = append(of, o.of)
		}
	}
	if typ, known := f.typeOf(in, x.X); known {
		typ = f.nearest(typ, func(of string) bool { return f.hasField(of, x.Sel.Name) })
		return table{typ, x.Sel.Name}, slices.Contains(of, typ)
	}
	if len(of) != 1 {
		return table{}, false
	}
	return table{of[0], x.Sel.Name}, true
}

// values judges what the package gives to the field of t.
func (f *folder) values(t table) {
	f.each(func(in []scope, n ast.Node) {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if x.Type != nil {
				f.fill(in, t, x, x.Type)
			}
		case *ast.AssignStmt:
			for i, to := range x.Lhs {
				if got, ok := f.fromTable(in, to); ok && got == t && i < len(x.Rhs) {
					f.message(in, x.Rhs[i])
				}
			}
		}
	})
}

// fill judges the field of t in a literal of type typ, and in those inside it that leave
// their type out.
func (f *folder) fill(in []scope, t table, lit *ast.CompositeLit, typ ast.Expr) {
	if inner := element(typ); inner != nil {
		for _, e := range lit.Elts {
			if pair, ok := e.(*ast.KeyValueExpr); ok {
				e = pair.Value
			}
			if of, ok := e.(*ast.CompositeLit); ok && of.Type == nil {
				f.fill(in, t, of, inner)
			}
		}
		return
	}
	if typeName(typ) == t.of {
		f.fillOne(in, t, lit)
	}
}

func (f *folder) fillOne(in []scope, t table, lit *ast.CompositeLit) {
	for _, e := range lit.Elts {
		pair, ok := e.(*ast.KeyValueExpr)
		if !ok {
			f.say(e, "name the fields of this %s, since the message of a line is its %s", t.of, t.field)
			return
		}
		if key, ok := pair.Key.(*ast.Ident); ok && key.Name == t.field {
			f.message(in, pair.Value)
		}
	}
}

// element is what a slice, an array or a map holds, nil for any other type.
func element(typ ast.Expr) ast.Expr {
	switch x := typ.(type) {
	case *ast.ArrayType:
		return x.Elt
	case *ast.MapType:
		return x.Value
	}
	return nil
}

// detail refuses the text of an error as the sentence for a person, among the arguments of a
// line and in an attribute such as slog.String("detail", ...).
func (f *folder) detail(in []scope, call *ast.CallExpr) {
	for i, a := range call.Args {
		if attr, ok := a.(*ast.CallExpr); ok {
			f.detail(in, attr)
		}
		if key, ok := f.text(in, a); !ok || key != "detail" || i+1 >= len(call.Args) {
			continue
		}
		if n := errorIn(call.Args[i+1]); n != nil {
			f.say(n, "detail is the text of an error, which belongs into the field error")
		}
	}
}

// errorIn finds err.Error() anywhere in e, and an error by its name but in the arguments of a
// function of the program: adviceFor(err) gives a sentence of its own.
func errorIn(e ast.Expr) (found ast.Node) {
	ast.Inspect(e, func(n ast.Node) bool {
		if found != nil {
			return false
		}
		if isError(n) {
			found = n
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || isFmt(call) {
			return true
		}
		for _, a := range call.Args {
			if inner, ok := a.(*ast.CallExpr); ok && found == nil {
				found = errorIn(inner)
			}
		}
		return false
	})
	return found
}

func isError(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.Ident:
		return x.Name == "err" || strings.HasSuffix(x.Name, "Err")
	case *ast.CallExpr:
		fun, ok := x.Fun.(*ast.SelectorExpr)
		return ok && fun.Sel.Name == "Error" && len(x.Args) == 0
	}
	return false
}

func isFmt(call *ast.CallExpr) bool {
	fun, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	from, ok := fun.X.(*ast.Ident)
	return ok && from.Name == "fmt"
}

// text is the constant string that e is, in the functions around it.
func (f *folder) text(in []scope, e ast.Expr) (string, bool) { return f.resolve(in, e, 9) }

// resolve is text through at most deep constants, since one can name itself through another
// of the same name.
func (f *folder) resolve(in []scope, e ast.Expr, deep int) (string, bool) {
	if deep == 0 {
		return "", false
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		return literal(x)
	case *ast.ParenExpr:
		return f.resolve(in, x.X, deep)
	case *ast.BinaryExpr:
		a, first := f.resolve(in, x.X, deep-1)
		b, second := f.resolve(in, x.Y, deep-1)
		return a + b, first && second
	case *ast.Ident:
		for _, s := range slices.Backward(in) {
			if value, ok := f.locals[s.body][x.Name]; ok {
				return f.resolve(in, value, deep-1)
			}
		}
		return f.constants[f.of+"."+x.Name].resolve(deep - 1)
	case *ast.SelectorExpr:
		if from, ok := x.X.(*ast.Ident); ok {
			return f.constants[cmp.Or(f.aliases[from.Name], from.Name)+"."+x.Sel.Name].resolve(deep - 1)
		}
	}
	return "", false
}

func (c constant) resolve(deep int) (string, bool) {
	if c.of == nil {
		return "", false
	}
	return c.of.resolve(nil, c.value, deep)
}

func literal(e ast.Expr) (string, bool) {
	if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
		text, err := strconv.Unquote(b.Value)
		return text, err == nil
	}
	return "", false
}

// parameter finds e among the parameters and receivers of the functions around it, the
// innermost first. The place of a receiver is -1.
func parameter(in []scope, e ast.Expr) (s scope, place int, field *ast.Field) {
	id, ok := e.(*ast.Ident)
	if !ok {
		return s, 0, nil
	}
	named := func(n *ast.Ident) bool { return n.Name == id.Name }
	for _, s := range slices.Backward(in) {
		i := 0
		for _, field := range s.typ.Params.List {
			if n := slices.IndexFunc(field.Names, named); n >= 0 {
				return s, i + n, field
			}
			i += max(1, len(field.Names))
		}
		if s.recv != nil && len(s.recv.List) > 0 && slices.ContainsFunc(s.recv.List[0].Names, named) {
			return s, -1, s.recv.List[0]
		}
	}
	return s, 0, nil
}

// receiver is the type that a method belongs to, "" for a function.
func receiver(of *ast.FieldList) string {
	if of == nil || len(of.List) == 0 {
		return ""
	}
	return typeName(of.List[0].Type)
}

// typeName is the last word of a type: Logger for *slog.Logger.
func typeName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return typeName(x.X)
	case *ast.IndexExpr:
		return typeName(x.X)
	case *ast.IndexListExpr:
		return typeName(x.X)
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.Ident:
		return x.Name
	}
	return ""
}
