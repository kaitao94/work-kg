// Package gocode 用 Go 官方类型检查（go/packages）精确抽取代码图：
// 方法 ID 带接收者类型，接口到实现按 types.Implements 判定，路由与 handler 按类型解析连线。
package gocode

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/kaitao94/work-kg/store"
)

// Options 控制一次仓库抽取。
type Options struct {
	Repo        string   // 仓名，写入节点 repo 字段
	Dir         string   // 仓根目录（含 go.mod，或其子目录含多个 go.mod）
	KnownPrefix []string // 视为「我们的代码」的包路径前缀；只记录指向这些包的调用
	ClientPkgs  []string // 发起跨服务 HTTP 调用的包目录（相对仓根），在其中收集路径字面量
	// DIGroups：dig 分组名 -> 路由前缀（如 "api" -> "/aichat/api"）。
	// ai-chat 的 RegInfo 只写相对路径，前缀由 `c.Provide(New, dig.Group("api"))` 在运行时决定；
	// 抽取时按「RegInfo 所在方法的接收者类型 = 哪个构造函数的返回类型 = 哪个分组」还原。
	DIGroups map[string]string
}

// pendingRoute 是等待 dig 分组前缀的 RegInfo 路由。
type pendingRoute struct {
	owner, path, handler, file, evidence string
	line                                 int
}

// Result 是一次抽取的产出。
type Result struct {
	Nodes []store.Node
	Edges []store.Edge
	// Routes 记录本仓路由：完整路径 -> handler 节点 ID，供跨服务连线使用。
	Routes map[string][]string
	// ClientCalls 记录跨服务调用：调用方函数 ID -> 路径字面量列表。
	ClientCalls map[string][]PathRef
	Warnings    []string

	pending   []pendingRoute
	ctorGroup map[string]string            // 构造函数 ID -> dig 分组名
	ctorTypes map[string][]string          // 函数 ID -> 它返回的具体命名类型 ID（声明返回接口时看函数体 return）
	typeTable map[string]string            // 模型结构体 ID -> 表名（来自 TableName()）
	typeRefs  map[string]map[string]string // 函数 ID -> 引用到的自家命名类型 ID -> 首次出现位置
}

// PathRef 是一个路径字面量及其出现位置。
type PathRef struct {
	Path     string
	Evidence string
}

var (
	// 路径字面量：/a/b 或 a/b（console 的 aichat client 写不带前导斜杠的相对路径）
	pathLit  = regexp.MustCompile(`^/?[A-Za-z][A-Za-z0-9_\-]*(/[A-Za-z0-9_\-.{}:]*)+$|^/[A-Za-z0-9_\-]+$`)
	sqlTable = regexp.MustCompile("(?i)\\b(?:from|join|into|update|table)\\s+`?([a-z_][a-z0-9_]{2,})`?")
	sqlNoise = map[string]bool{"select": true, "where": true, "set": true, "values": true, "dual": true, "the": true, "if": true, "not": true, "exists": true, "information_schema": true}
	ginVerbs = map[string]bool{"GET": true, "POST": true, "PUT": true, "DELETE": true, "PATCH": true, "Any": true, "Handle": true}
)

// FuncID 返回函数/方法的稳定节点 ID：方法带接收者类型名。
func FuncID(f *types.Func) string {
	if f.Pkg() == nil {
		return "go:builtin." + f.Name()
	}
	sig, _ := f.Type().(*types.Signature)
	if sig != nil && sig.Recv() != nil {
		return "go:" + f.Pkg().Path() + "." + recvName(sig.Recv().Type()) + "." + f.Name()
	}
	return "go:" + f.Pkg().Path() + "." + f.Name()
}

func recvName(t types.Type) string {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	switch tt := t.(type) {
	case *types.Named:
		return tt.Obj().Name()
	case *types.Alias:
		return tt.Obj().Name()
	}
	// 接口方法的接收者是接口本身（匿名时退化为类型字符串）
	return strings.TrimPrefix(t.String(), "*")
}

// TypeID 返回命名类型的节点 ID。
func TypeID(obj types.Object) string { return "go:" + obj.Pkg().Path() + "." + obj.Name() }

// Extract 加载仓内全部 Go 包并抽取节点与边。
func Extract(opt Options) (*Result, error) {
	modDirs, err := findModules(opt.Dir)
	if err != nil {
		return nil, err
	}
	res := &Result{Routes: map[string][]string{}, ClientCalls: map[string][]PathRef{}, ctorGroup: map[string]string{}, ctorTypes: map[string][]string{}, typeTable: map[string]string{}, typeRefs: map[string]map[string]string{}}
	for _, md := range modDirs {
		if err := extractModule(opt, md, res); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("module %s: %v", md, err))
		}
	}
	return res, nil
}

// findModules 返回目录下所有 go.mod 所在目录（跳过隐藏目录、vendor、node_modules）。
func findModules(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			n := d.Name()
			if p != root && (strings.HasPrefix(n, ".") || n == "vendor" || n == "node_modules" || n == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.mod" {
			out = append(out, filepath.Dir(p))
		}
		return nil
	})
	return out, err
}

func extractModule(opt Options, modDir string, res *Result) error {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes |
			packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule,
		Dir: modDir,
		// 本机 shell 设了 GOSUMDB=off，会让 go1.26 工具链校验失败；这里固定用官方校验库。
		Env: append(os.Environ(), "GOSUMDB=sum.golang.org"),
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return fmt.Errorf("load packages: %w", err)
	}
	ours := func(p *types.Package) bool {
		if p == nil {
			return false
		}
		for _, pre := range opt.KnownPrefix {
			if strings.HasPrefix(p.Path(), pre) {
				return true
			}
		}
		return false
	}
	var named []*types.TypeName // 本模块所有命名类型，用于接口实现判定
	for _, pkg := range pkgs {
		for _, e := range pkg.Errors {
			res.Warnings = append(res.Warnings, e.Error())
		}
		if pkg.TypesInfo == nil {
			continue
		}
		ex := &fileWalker{opt: opt, pkg: pkg, res: res, ours: ours, groups: map[types.Object]string{}}
		for _, f := range pkg.Syntax {
			ex.file = pkg.Fset.Position(f.Pos()).Filename
			ex.walkFile(f)
		}
		scope := pkg.Types.Scope()
		for _, name := range scope.Names() {
			if tn, ok := scope.Lookup(name).(*types.TypeName); ok {
				named = append(named, tn)
			}
		}
	}
	addImplements(named, pkgs, opt, res)
	resolvePending(opt, res)
	resolveModelTables(res)
	return nil
}

// resolveModelTables：函数里引用了带 TableName() 的模型结构体（xorm/gorm 的 Insert(&M{})、Find(&[]M) 等），
// 就记一条「函数 USES_TABLE 表」。这是按类型引用推的，不区分读写。
func resolveModelTables(res *Result) {
	for fn, refs := range res.typeRefs {
		for tid, ev := range refs {
			if t, ok := res.typeTable[tid]; ok {
				res.Edges = append(res.Edges, store.Edge{Src: fn, Dst: "table:" + t, Kind: "USES_TABLE", Evidence: ev})
			}
		}
	}
	res.typeRefs = map[string]map[string]string{}
}

// resolvePending 给 RegInfo 路由补上 dig 分组前缀；找不到分组的保留原路径并告警。
func resolvePending(opt Options, res *Result) {
	provided := map[string]string{} // 具体类型 ID -> dig 分组
	for ctor, g := range res.ctorGroup {
		for _, t := range res.ctorTypes[ctor] {
			provided[t] = g
		}
	}
	for _, p := range res.pending {
		path := p.path
		if g, ok := provided[p.owner]; ok {
			if pre, ok := opt.DIGroups[g]; ok {
				path = joinPath(pre, p.path)
			} else {
				res.Warnings = append(res.Warnings, "dig group without prefix config: "+g)
			}
		} else {
			res.Warnings = append(res.Warnings, "route owner not provided to any dig group: "+p.evidence)
		}
		rid := "route:" + opt.Repo + ":" + path
		res.Nodes = append(res.Nodes, store.Node{ID: rid, Kind: "route", Name: path, File: p.file, Line: p.line})
		res.Edges = append(res.Edges, store.Edge{Src: rid, Dst: p.handler, Kind: "HANDLES", Evidence: p.evidence})
		res.Routes[path] = append(res.Routes[path], p.handler)
	}
	res.pending = nil
}

// trackProvide 记录 `c.Provide(ctor, dig.Group("g"))`：ctor 第一个返回值的命名类型归入分组 g。
func (w *fileWalker) trackProvide(x *ast.CallExpr, callee *types.Func) {
	if callee == nil || callee.Name() != "Provide" || len(x.Args) < 2 {
		return
	}
	ctor := w.calleeFunc(x.Args[0])
	if ctor == nil {
		return
	}
	var group string
	for _, a := range x.Args[1:] {
		if c, ok := a.(*ast.CallExpr); ok {
			if f := w.calleeFunc(c.Fun); f != nil && f.Name() == "Group" && len(c.Args) == 1 {
				group, _ = w.stringConst(c.Args[0])
			}
		}
	}
	if group == "" {
		return
	}
	w.res.ctorGroup[FuncID(ctor)] = group
}

type fileWalker struct {
	opt    Options
	pkg    *packages.Package
	res    *Result
	ours   func(*types.Package) bool
	file   string
	groups map[types.Object]string // gin RouterGroup 变量 -> 路径前缀
	// curRecv 是正在遍历的方法的接收者类型 ID（函数时为空），用于把 RegInfo 归到 dig 分组
	curRecv string
}

func (w *fileWalker) rel(pos token.Pos) (string, int) {
	p := w.pkg.Fset.Position(pos)
	r, err := filepath.Rel(w.opt.Dir, p.Filename)
	if err != nil {
		r = p.Filename
	}
	return r, p.Line
}

func (w *fileWalker) evidence(pos token.Pos) string {
	f, l := w.rel(pos)
	return fmt.Sprintf("%s/%s:%d", w.opt.Repo, f, l)
}

func (w *fileWalker) isClientFile() bool {
	r, _ := filepath.Rel(w.opt.Dir, w.file)
	for _, c := range w.opt.ClientPkgs {
		if strings.HasPrefix(r, strings.TrimSuffix(c, "/")+"/") {
			return true
		}
	}
	return false
}

func (w *fileWalker) walkFile(f *ast.File) {
	info := w.pkg.TypesInfo
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				obj := info.Defs[ts.Name]
				if obj == nil {
					continue
				}
				kind := "struct"
				if _, ok := ts.Type.(*ast.InterfaceType); ok {
					kind = "interface"
				}
				file, line := w.rel(ts.Pos())
				w.res.Nodes = append(w.res.Nodes, store.Node{ID: TypeID(obj), Kind: kind, Name: ts.Name.Name, File: file, Line: line, Text: w.pkg.PkgPath})
			}
		case *ast.FuncDecl:
			fn, ok := info.Defs[d.Name].(*types.Func)
			if !ok {
				continue
			}
			id := FuncID(fn)
			kind := "func"
			w.curRecv = ""
			if d.Recv != nil {
				kind = "method"
				rt := fn.Type().(*types.Signature).Recv().Type()
				if p, ok := rt.(*types.Pointer); ok {
					rt = p.Elem()
				}
				if nt, ok := rt.(*types.Named); ok {
					w.curRecv = TypeID(nt.Obj())
				}
			}
			file, line := w.rel(d.Pos())
			w.res.Nodes = append(w.res.Nodes, store.Node{ID: id, Kind: kind, Name: d.Name.Name, File: file, Line: line, Text: types.ObjectString(fn, types.RelativeTo(fn.Pkg()))})
			if d.Name.Name == "TableName" && d.Recv != nil && d.Body != nil {
				w.tableNameMethod(fn, d)
			}
			if d.Body != nil {
				w.recordReturnTypes(id, fn, d.Body)
				w.walkBody(id, d.Body)
			}
		}
	}
}

// recordReturnTypes 记录函数第一个返回值的具体命名类型：声明是具体类型就用它，
// 声明是接口（如 interfaces.GinController）就看函数体里 return 表达式的静态类型。
func (w *fileWalker) recordReturnTypes(id string, fn *types.Func, body *ast.BlockStmt) {
	sig := fn.Type().(*types.Signature)
	if sig.Results().Len() == 0 {
		return
	}
	add := func(t types.Type) {
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		if nt, ok := t.(*types.Named); ok && !types.IsInterface(nt) {
			w.res.ctorTypes[id] = append(w.res.ctorTypes[id], TypeID(nt.Obj()))
		}
	}
	decl := sig.Results().At(0).Type()
	if !types.IsInterface(decl) {
		add(decl)
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) > 0 {
			if t := w.pkg.TypesInfo.TypeOf(r.Results[0]); t != nil {
				add(t)
			}
		}
		return true
	})
}

// tableNameMethod 处理 xorm/gorm 的 `func (T) TableName() string { return "x" }`。
func (w *fileWalker) tableNameMethod(fn *types.Func, d *ast.FuncDecl) {
	sig := fn.Type().(*types.Signature)
	ast.Inspect(d.Body, func(n ast.Node) bool {
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return true
		}
		if s, ok := w.stringConst(ret.Results[0]); ok && s != "" {
			recv := sig.Recv().Type()
			if p, ok := recv.(*types.Pointer); ok {
				recv = p.Elem()
			}
			if nt, ok := recv.(*types.Named); ok {
				w.addTable(TypeID(nt.Obj()), s, ret.Pos())
				w.res.typeTable[TypeID(nt.Obj())] = strings.ToLower(s)
			}
		}
		return true
	})
}

func (w *fileWalker) addTable(src, table string, pos token.Pos) {
	t := strings.ToLower(table)
	w.res.Nodes = append(w.res.Nodes, store.Node{ID: "table:" + t, Kind: "table", Name: t, Repo: "tables"})
	w.res.Edges = append(w.res.Edges, store.Edge{Src: src, Dst: "table:" + t, Kind: "USES_TABLE", Evidence: w.evidence(pos)})
}

func (w *fileWalker) stringConst(e ast.Expr) (string, bool) {
	tv, ok := w.pkg.TypesInfo.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// calleeFunc 解析调用表达式指向的 *types.Func（含方法值 ctrl.Status 这种非调用引用）。
func (w *fileWalker) calleeFunc(e ast.Expr) *types.Func {
	switch x := e.(type) {
	case *ast.Ident:
		f, _ := w.pkg.TypesInfo.Uses[x].(*types.Func)
		return f
	case *ast.SelectorExpr:
		if sel, ok := w.pkg.TypesInfo.Selections[x]; ok {
			f, _ := sel.Obj().(*types.Func)
			return f
		}
		f, _ := w.pkg.TypesInfo.Uses[x.Sel].(*types.Func)
		return f
	case *ast.ParenExpr:
		return w.calleeFunc(x.X)
	case *ast.IndexExpr: // 泛型实例化
		return w.calleeFunc(x.X)
	}
	return nil
}

func (w *fileWalker) walkBody(caller string, body *ast.BlockStmt) {
	client := w.isClientFile()
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			w.trackGroup(x)
		case *ast.CallExpr:
			callee := w.calleeFunc(x.Fun)
			if callee != nil && w.ours(callee.Pkg()) {
				w.res.Edges = append(w.res.Edges, store.Edge{Src: caller, Dst: FuncID(callee), Kind: "CALLS", Evidence: w.evidence(x.Pos())})
			}
			w.route(x, callee)
			w.trackProvide(x, callee)
			w.tableCall(caller, x, callee)
		case *ast.BinaryExpr:
			// "SELECT ... " + "FROM t WHERE ..." 拼接：按整体常量值判断
			if v, ok := w.stringConst(x); ok {
				w.sqlTables(caller, v, x.Pos())
			}
		case *ast.Ident:
			// 引用包级 SQL 常量：const signupSQL = "SELECT ... FROM ai_chat_signup_daily ..."
			if c, ok := w.pkg.TypesInfo.Uses[x].(*types.Const); ok && c.Val().Kind() == constant.String {
				w.sqlTables(caller, constant.StringVal(c.Val()), x.Pos())
			}
			if tn, ok := w.pkg.TypesInfo.Uses[x].(*types.TypeName); ok && w.ours(tn.Pkg()) {
				m := w.res.typeRefs[caller]
				if m == nil {
					m = map[string]string{}
					w.res.typeRefs[caller] = m
				}
				if _, seen := m[TypeID(tn)]; !seen {
					m[TypeID(tn)] = w.evidence(x.Pos())
				}
			}
		case *ast.BasicLit:
			if x.Kind != token.STRING {
				return true
			}
			s, ok := w.stringConst(x)
			if !ok {
				return true
			}
			if client && pathLit.MatchString(s) && strings.Count(s, "/") >= 1 && !strings.Contains(s, ".go") {
				w.res.ClientCalls[caller] = append(w.res.ClientCalls[caller], PathRef{Path: s, Evidence: w.evidence(x.Pos())})
			}
			w.sqlTables(caller, s, x.Pos())
		}
		return true
	})
}

// sqlTables 从一段（可能是）SQL 文本里抽表名，记为 caller USES_TABLE。
func (w *fileWalker) sqlTables(caller, s string, pos token.Pos) {
	if len(s) <= 12 || !strings.ContainsAny(s, " \n") || !looksLikeSQL(s) {
		return
	}
	for _, m := range sqlTable.FindAllStringSubmatchIndex(s, -1) {
		name := s[m[2]:m[3]]
		if sqlNoise[strings.ToLower(name)] {
			continue
		}
		// ON DUPLICATE KEY UPDATE col = VALUES(col)：UPDATE 后面是列名不是表名
		if strings.HasSuffix(strings.ToUpper(strings.TrimRight(s[:m[0]], " \n\t")), "KEY") {
			continue
		}
		if rest := strings.TrimLeft(s[m[1]:], " `\n\t"); strings.HasPrefix(rest, "=") {
			continue
		}
		w.addTable(caller, name, pos)
	}
}

func looksLikeSQL(s string) bool {
	u := strings.ToUpper(s)
	return strings.Contains(u, "SELECT ") || strings.Contains(u, "UPDATE ") || strings.Contains(u, "INSERT ") || strings.Contains(u, "DELETE ")
}

// tableCall 处理 xorm/gorm 的 `.Table("x")` 调用。
func (w *fileWalker) tableCall(caller string, x *ast.CallExpr, callee *types.Func) {
	if callee == nil || callee.Name() != "Table" || len(x.Args) != 1 {
		return
	}
	if s, ok := w.stringConst(x.Args[0]); ok && s != "" && !strings.ContainsAny(s, " ") {
		w.addTable(caller, s, x.Pos())
	}
}

// trackGroup 记录 `api := router.Group("/api/v1")` 的前缀（支持嵌套 group）。
func (w *fileWalker) trackGroup(a *ast.AssignStmt) {
	if len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		return
	}
	call, ok := a.Rhs[0].(*ast.CallExpr)
	if !ok {
		return
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Group" || len(call.Args) < 1 {
		return
	}
	prefix, ok := w.stringConst(call.Args[0])
	if !ok {
		return
	}
	if base := w.groupPrefix(sel.X); base != "" {
		prefix = joinPath(base, prefix)
	}
	if id, ok := a.Lhs[0].(*ast.Ident); ok {
		obj := w.pkg.TypesInfo.Defs[id]
		if obj == nil {
			obj = w.pkg.TypesInfo.Uses[id]
		}
		if obj != nil {
			w.groups[obj] = prefix
		}
	}
}

func (w *fileWalker) groupPrefix(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		if obj := w.pkg.TypesInfo.Uses[id]; obj != nil {
			return w.groups[obj]
		}
	}
	return ""
}

func joinPath(a, b string) string {
	return strings.TrimSuffix(a, "/") + "/" + strings.TrimPrefix(b, "/")
}

// route 识别两种注册：helpers.RegInfo("POST", "/path", handler) 与 gin 的 g.POST("/path", ..., handler)。
func (w *fileWalker) route(x *ast.CallExpr, callee *types.Func) {
	var path string
	var handler ast.Expr
	var prefix string
	switch {
	case callee != nil && callee.Name() == "RegInfo" && len(x.Args) >= 3:
		p, ok := w.stringConst(x.Args[1])
		if !ok {
			return
		}
		path, handler = p, x.Args[len(x.Args)-1]
	case callee != nil && ginVerbs[callee.Name()] && strings.Contains(callee.FullName(), "gin.") && len(x.Args) >= 2:
		argPath := x.Args[0]
		if callee.Name() == "Handle" && len(x.Args) >= 3 {
			argPath = x.Args[1]
		}
		p, ok := w.stringConst(argPath)
		if !ok {
			return
		}
		path, handler = p, x.Args[len(x.Args)-1]
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
			prefix = w.groupPrefix(sel.X)
		}
	case callee != nil && (callee.Name() == "Handle" || callee.Name() == "HandleFunc") && strings.HasPrefix(callee.FullName(), "(*net/http.ServeMux)") && len(x.Args) == 2:
		// Go 1.22 ServeMux 模式串："GET /api/me" 或 "/api/me"
		p, ok := w.stringConst(x.Args[0])
		if !ok {
			return
		}
		if i := strings.Index(p, " "); i > 0 {
			p = strings.TrimSpace(p[i+1:])
		}
		path, handler = p, x.Args[1]
	default:
		return
	}
	if prefix != "" {
		path = joinPath(prefix, path)
	}
	rid := "route:" + w.opt.Repo + ":" + path
	file, line := w.rel(x.Pos())
	h := w.resolveHandler(handler)
	if callee.Name() == "RegInfo" && len(w.opt.DIGroups) > 0 && h != nil && w.curRecv != "" {
		w.res.pending = append(w.res.pending, pendingRoute{owner: w.curRecv, path: path, handler: FuncID(h), file: file, line: line, evidence: w.evidence(x.Pos())})
		return
	}
	w.res.Nodes = append(w.res.Nodes, store.Node{ID: rid, Kind: "route", Name: path, File: file, Line: line})
	if _, isLit := handler.(*ast.FuncLit); isLit {
		return // 内联匿名 handler（如 /health），没有可连的函数节点
	}
	if h != nil {
		hid := FuncID(h)
		w.res.Edges = append(w.res.Edges, store.Edge{Src: rid, Dst: hid, Kind: "HANDLES", Evidence: w.evidence(x.Pos())})
		w.res.Routes[path] = append(w.res.Routes[path], hid)
	} else {
		w.res.Warnings = append(w.res.Warnings, "route handler unresolved: "+w.evidence(x.Pos()))
		w.res.Routes[path] = append(w.res.Routes[path], rid)
	}
}

// resolveHandler 找 handler 表达式背后真正的业务函数：
//
//	ctrl.Status                         -> Status
//	goalGet(d.Goal)                     -> goalGet（handler 工厂）
//	httpx.Wrap(meHandler(d.Engine))     -> meHandler（剥掉包装层，取实参里的函数）
func (w *fileWalker) resolveHandler(e ast.Expr) *types.Func {
	if f := w.calleeFunc(e); f != nil {
		return f
	}
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return nil
	}
	for i := len(call.Args) - 1; i >= 0; i-- {
		switch call.Args[i].(type) {
		case *ast.CallExpr, *ast.Ident, *ast.SelectorExpr:
			if f := w.resolveHandler(call.Args[i]); f != nil {
				return f
			}
		}
	}
	return w.calleeFunc(call.Fun)
}

// addImplements 为本模块内「具体类型 实现 接口」连边，同时连方法级边，
// 让「谁调用了 I.M」能追到「T.M」。
func addImplements(named []*types.TypeName, pkgs []*packages.Package, opt Options, res *Result) {
	var ifaces, concretes []*types.TypeName
	seen := map[string]bool{}
	for _, tn := range named {
		if seen[TypeID(tn)] {
			continue
		}
		seen[TypeID(tn)] = true
		if types.IsInterface(tn.Type()) {
			if it, ok := tn.Type().Underlying().(*types.Interface); ok && it.NumMethods() > 0 {
				ifaces = append(ifaces, tn)
			}
		} else {
			concretes = append(concretes, tn)
		}
	}
	sort.Slice(ifaces, func(i, j int) bool { return TypeID(ifaces[i]) < TypeID(ifaces[j]) })
	for _, c := range concretes {
		ptr := types.NewPointer(c.Type())
		for _, i := range ifaces {
			it := i.Type().Underlying().(*types.Interface)
			if !types.Implements(c.Type(), it) && !types.Implements(ptr, it) {
				continue
			}
			res.Edges = append(res.Edges, store.Edge{Src: TypeID(c), Dst: TypeID(i), Kind: "IMPLEMENTS"})
			ms := types.NewMethodSet(ptr)
			for k := 0; k < it.NumMethods(); k++ {
				im := it.Method(k)
				if sel := ms.Lookup(im.Pkg(), im.Name()); sel != nil {
					if cf, ok := sel.Obj().(*types.Func); ok {
						res.Edges = append(res.Edges, store.Edge{Src: FuncID(cf), Dst: "go:" + i.Pkg().Path() + "." + i.Name() + "." + im.Name(), Kind: "IMPLEMENTS"})
					}
				}
			}
		}
	}
}
