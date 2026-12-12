package resource

import (
	"fmt"
	"sort"
	"strings"

	"github.com/stopyellingatme/spinup/internal/gen/fields"
	"github.com/stopyellingatme/spinup/internal/project"
)

// field holds the names of one field in each generated layer.
type field struct {
	fields.Field
	// col is the SQL column and the JSON property.
	col string
	// store is the Go field name in the sqlc structs.
	store string
	// api is the Go field name in the oapi-codegen structs.
	api string
}

// resourceCode holds the names that the Go files of one resource use.
type resourceCode struct {
	spec   Spec
	module string
	fields []field
	// row is the sqlc model struct, such as "Todo".
	row string
	// item is the API schema type, such as "Todo".
	item string
	// conv is the lower camel case prefix of the conversion functions.
	conv string
	// deniedRole is outside the roles that can use this resource.
	deniedRole string
	// newServer reports that this plan also writes server.go.
	newServer bool
	// boundedOffset reports that server.go rejects an offset above maxOffset.
	boundedOffset bool
}

func newResourceCode(spec Spec, module, deniedRole string) resourceCode {
	rc := resourceCode{
		spec:       spec,
		module:     module,
		row:        storeStruct(spec.Name.Table()),
		item:       spec.Name.Pascal(),
		conv:       spec.Name.Camel(),
		deniedRole: deniedRole,
	}
	for _, f := range spec.Fields {
		rc.fields = append(rc.fields, field{Field: f, col: f.Column(), store: storeName(f.Column()), api: apiName(f.Column())})
	}
	return rc
}

func (rc resourceCode) imports() []string {
	imports := []string{
		rc.module + "/db/migrations",
		rc.module + "/internal/gen",
		rc.module + "/internal/handlers",
		rc.module + "/internal/routes",
		rc.module + "/internal/store",
		"github.com/stopyellingatme/spinup/kit/auth",
		"github.com/stopyellingatme/spinup/kit/auth/authtest",
	}
	// goFile imports a package only when the code uses it.
	return append(imports, rc.module+"/internal/roles")
}

// pgtypeOf returns the pgtype struct and its value field of a nullable column
// that sqlc maps to a pgtype value, or "" for other columns.
func pgtypeOf(f fields.Field) (typ, value string) {
	switch f.Type.Name {
	case "string", "text", "enum":
		return "Text", "String"
	case "int":
		return "Int4", "Int32"
	case "bigint", "ref":
		return "Int8", "Int64"
	case "bool":
		return "Bool", "Bool"
	case "float":
		return "Float8", "Float64"
	case "decimal":
		return "Numeric", ""
	}
	return "", ""
}

// storeType returns the Go type that sqlc uses for the column of f (with the
// overrides in api/sqlc.yaml).
func storeType(f fields.Field) string {
	if f.Nullable {
		if typ, _ := pgtypeOf(f); typ != "" {
			return "pgtype." + typ
		}
		switch f.Type.Name {
		case "time", "date":
			return "*time.Time"
		case "uuid":
			return "*uuid.UUID"
		}
	}
	switch f.Type.Name {
	case "date":
		return "time.Time"
	case "enum":
		return "string"
	case "ref":
		return "int64"
	}
	return f.Type.GoStore
}

// enumType returns the oapi-codegen type of an enum property in schema.
func enumType(schema string, f field) string {
	return "gen." + schema + f.api
}

// fromStore writes the function that converts a store row to the API type.
// It returns true when the function also returns an error.
func (rc resourceCode) fromStore(g *goFile) bool {
	withErr := false
	for _, f := range rc.fields {
		if f.Type.Name == "json" || (f.Nullable && f.Type.Name == "decimal") {
			withErr = true
		}
	}
	name := rc.conv + "FromStore"
	result, zero := "gen."+rc.item, "gen."+rc.item+"{}"
	g.p("// %s converts a store row to the API type.", name)
	if withErr {
		g.p("func %s(row store.%s) (%s, error) {", name, rc.row, result)
	} else {
		g.p("func %s(row store.%s) %s {", name, rc.row, result)
	}
	g.p("item := %s{", result)
	g.p("Id: row.ID,")
	if rc.spec.Owned {
		// oapi-codegen gives a read-only property a pointer type.
		g.p("TenantId: &row.TenantID,")
	}
	var blocks []string
	for _, f := range rc.fields {
		src := "row." + f.store
		dst := "item." + f.api
		if !f.Nullable {
			switch f.Type.Name {
			case "date":
				g.p("%s: openapi_types.Date{Time: %s},", f.api, src)
			case "enum":
				g.p("%s: %s(%s),", f.api, enumType(rc.item, f), src)
			case "json":
				blocks = append(blocks, fmt.Sprintf("if err := json.Unmarshal(%s, &%s); err != nil {\nreturn %s, fmt.Errorf(\"decode %s.%s: %%w\", err)\n}", src, dst, zero, rc.spec.Name.Table(), f.col))
			default:
				g.p("%s: %s,", f.api, src)
			}
			continue
		}
		typ, value := pgtypeOf(f.Field)
		switch {
		case f.Type.Name == "enum":
			blocks = append(blocks, fmt.Sprintf("if %s.Valid {\nvalue := %s(%s.String)\n%s = &value\n}", src, enumType(rc.item, f), src, dst))
		case f.Type.Name == "decimal":
			blocks = append(blocks, fmt.Sprintf("if %s.Valid {\nvalue, err := %s.Value()\nif err != nil {\nreturn %s, fmt.Errorf(\"read %s.%s: %%w\", err)\n}\ntext := fmt.Sprint(value)\n%s = &text\n}", src, src, zero, rc.spec.Name.Table(), f.col, dst))
		case typ != "":
			blocks = append(blocks, fmt.Sprintf("if %s.Valid {\n%s = &%s.%s\n}", src, dst, src, value))
		case f.Type.Name == "date":
			blocks = append(blocks, fmt.Sprintf("if %s != nil {\n%s = &openapi_types.Date{Time: *%s}\n}", src, dst, src))
		case f.Type.Name == "json":
			blocks = append(blocks, fmt.Sprintf("if %s != nil {\nif err := json.Unmarshal(%s, &%s); err != nil {\nreturn %s, fmt.Errorf(\"decode %s.%s: %%w\", err)\n}\n}", src, src, dst, zero, rc.spec.Name.Table(), f.col))
		default: // time and uuid: both sides are pointers.
			g.p("%s: %s,", f.api, src)
		}
	}
	g.p("CreatedAt: row.CreatedAt,")
	g.p("UpdatedAt: row.UpdatedAt,")
	g.p("}")
	for _, b := range blocks {
		g.p("%s", b)
	}
	if withErr {
		g.p("return item, nil")
	} else {
		g.p("return item")
	}
	g.p("}")
	g.p("")
	return withErr
}

// toStore writes the function that validates an API input and converts it
// to the store values of the create and update queries.
func (rc resourceCode) toStore(g *goFile) {
	single := len(rc.fields) == 1 && !rc.spec.Owned
	input := "gen." + rc.item + "Input"
	name := rc.conv + "Params"
	result := "store.Create" + rc.item + "Params"
	target := func(f field) string { return "params." + f.store }
	if single {
		result = storeType(rc.fields[0].Field)
		target = func(field) string { return "params" }
	}
	needsErrs := false
	for _, f := range rc.fields {
		switch f.Type.Name {
		case "enum", "json", "decimal":
			needsErrs = true
		}
	}
	g.p("// %s validates an API input and converts it to store values.", name)
	g.p("func %s(in %s) (%s, error) {", name, input, result)
	if needsErrs {
		g.p("var errs []httpx.FieldError")
	}
	var literal, blocks []string
	for _, f := range rc.fields {
		src := "in." + f.api
		dst := target(f)
		if !f.Nullable {
			switch f.Type.Name {
			case "date":
				literal = append(literal, src+".Time")
			case "enum":
				literal = append(literal, "string("+src+")")
				blocks = append(blocks, fmt.Sprintf("if !%s.Valid() {\nerrs = append(errs, httpx.FieldError{Field: %q, Message: %q})\n}", src, f.col, "must be one of: "+strings.Join(f.Type.Enum, ", ")))
			case "decimal":
				literal = append(literal, src)
				blocks = append(blocks, fmt.Sprintf("if err := new(pgtype.Numeric).Scan(%s); err != nil {\nerrs = append(errs, httpx.FieldError{Field: %q, Message: %q})\n}", src, f.col, "must be a decimal number"))
			case "json":
				literal = append(literal, "")
				blocks = append(blocks, fmt.Sprintf("if %s == nil {\nerrs = append(errs, httpx.FieldError{Field: %q, Message: %q})\n} else {\ndata, err := json.Marshal(%s)\nif err != nil {\nreturn %s, err\n}\n%s = data\n}", src, f.col, "must be a JSON object", src, zeroOf(result), dst))
			default:
				literal = append(literal, src)
			}
			continue
		}
		typ, value := pgtypeOf(f.Field)
		switch {
		case f.Type.Name == "enum":
			literal = append(literal, "")
			blocks = append(blocks, fmt.Sprintf("if %s != nil {\nif !%s.Valid() {\nerrs = append(errs, httpx.FieldError{Field: %q, Message: %q})\n}\n%s = pgtype.Text{String: string(*%s), Valid: true}\n}", src, src, f.col, "must be one of: "+strings.Join(f.Type.Enum, ", "), dst, src))
		case f.Type.Name == "decimal":
			literal = append(literal, "")
			blocks = append(blocks, fmt.Sprintf("if %s != nil {\nif err := %s.Scan(*%s); err != nil {\nerrs = append(errs, httpx.FieldError{Field: %q, Message: %q})\n}\n}", src, dst, src, f.col, "must be a decimal number"))
		case typ != "":
			literal = append(literal, "")
			blocks = append(blocks, fmt.Sprintf("if %s != nil {\n%s = pgtype.%s{%s: *%s, Valid: true}\n}", src, dst, typ, value, src))
		case f.Type.Name == "date":
			literal = append(literal, "")
			blocks = append(blocks, fmt.Sprintf("if %s != nil {\n%s = &%s.Time\n}", src, dst, src))
		case f.Type.Name == "json":
			literal = append(literal, "")
			blocks = append(blocks, fmt.Sprintf("if %s != nil {\ndata, err := json.Marshal(*%s)\nif err != nil {\nreturn %s, err\n}\n%s = data\n}", src, src, zeroOf(result), dst))
		default: // time and uuid: both sides are pointers.
			literal = append(literal, src)
		}
	}
	if single {
		if literal[0] != "" {
			g.p("params := %s", literal[0])
		} else {
			g.p("var params %s", result)
		}
	} else {
		g.p("params := %s{", result)
		for i, f := range rc.fields {
			if literal[i] != "" {
				g.p("%s: %s,", f.store, literal[i])
			}
		}
		g.p("}")
	}
	for _, b := range blocks {
		g.p("%s", b)
	}
	if needsErrs {
		g.p("if len(errs) > 0 {")
		g.p("return %s, invalid(errs)", zeroOf(result))
		g.p("}")
	}
	g.p("return params, nil")
	g.p("}")
	g.p("")
}

// zeroOf returns the zero value expression of a Go type.
func zeroOf(typ string) string {
	switch {
	case typ == "string":
		return `""`
	case typ == "bool":
		return "false"
	case strings.HasPrefix(typ, "*"), strings.HasPrefix(typ, "[]"):
		return "nil"
	case strings.HasPrefix(typ, "int"), strings.HasPrefix(typ, "float"):
		return "0"
	}
	return typ + "{}"
}

// handlersGo renders api/internal/handlers/<plural>.go.
func (rc resourceCode) handlersGo() ([]byte, error) {
	n := rc.spec.Name
	singular, plural := n.Pascal(), n.PluralPascal()
	words, pluralWords := strings.ReplaceAll(n.Snake(), "_", " "), strings.ReplaceAll(n.PluralSnake(), "_", " ")
	g := &goFile{pkg: "handlers", local: rc.imports()}
	g.p("func init() {")
	var required, known []string
	for _, f := range rc.fields {
		known = append(known, f.col)
		if !f.Nullable {
			required = append(required, f.col)
		}
	}
	sort.Strings(required)
	sort.Strings(known)
	g.p("required := []string{")
	for _, name := range required {
		g.p("%q,", name)
	}
	g.p("}")
	g.p("known := []string{")
	for _, name := range known {
		g.p("%q,", name)
	}
	g.p("}")
	for _, pattern := range []string{"POST /api/" + n.PluralSnake(), "PUT /api/" + n.PluralSnake() + "/{id}"} {
		g.p("requiredFields[%q] = required", pattern)
		g.p("knownFields[%q] = known", pattern)
	}
	g.p("}")
	g.p("")
	withErr := rc.fromStore(g)
	rc.toStore(g)
	single := len(rc.fields) == 1 && !rc.spec.Owned
	convert := func(ok string) {
		if withErr {
			g.p("item, err := %sFromStore(row)", rc.conv)
			g.p("if err != nil {")
			g.p("return nil, err")
			g.p("}")
			g.p("return %s(item), nil", ok)
		} else {
			g.p("return %s(%sFromStore(row)), nil", ok, rc.conv)
		}
	}

	// guard writes the checks at the start of an operation. Each write of a
	// shared resource needs an operator, and a role guard limits only the
	// reads of a shared resource (ADR 0043 section 5.7).
	guard := func(operation string, write bool) {
		if !rc.spec.Owned && !rc.spec.Shared && len(rc.spec.Roles) == 0 {
			return
		}
		operator := write && rc.spec.Shared
		roles := rc.spec.Roles
		if operator {
			roles = nil
		}
		if rc.spec.Owned || len(roles) > 0 || operator {
			g.p("user, ok := auth.UserFrom(ctx)")
		} else {
			g.p("_, ok := auth.UserFrom(ctx)")
		}
		if rc.spec.Owned {
			// A request with no active tenant has no rows (ADR 0043 section 5.6).
			g.p("if !ok || user.TenantID == 0 {")
			g.p("detail := \"A signed-in user with an active tenant is required.\"")
		} else {
			g.p("if !ok {")
			g.p("detail := \"A signed-in user is required.\"")
		}
		g.p("return gen.%s401ApplicationProblemPlusJSONResponse{Type: \"about:blank\", Status: http.StatusUnauthorized, Title: http.StatusText(http.StatusUnauthorized), Detail: &detail}, nil", operation)
		g.p("}")
		if operator {
			g.p("if !user.Operator {")
			g.p("detail := %q", operatorDetail(rc.spec))
			g.p("return gen.%s403ApplicationProblemPlusJSONResponse{Type: \"about:blank\", Status: http.StatusForbidden, Title: http.StatusText(http.StatusForbidden), Detail: &detail}, nil", operation)
			g.p("}")
		}
		if len(roles) > 0 {
			constants := make([]string, 0, len(roles))
			for _, role := range roles {
				constants = append(constants, "roles."+project.RoleConst(role))
			}
			g.p("if !user.HasRole(%s) {", strings.Join(constants, ", "))
			g.p("detail := \"Your role cannot use this resource. Try: sign in with an account that has a required role.\"")
			g.p("return gen.%s403ApplicationProblemPlusJSONResponse{Type: \"about:blank\", Status: http.StatusForbidden, Title: http.StatusText(http.StatusForbidden), Detail: &detail}, nil", operation)
			g.p("}")
		}
	}

	g.p("// List%s returns one page of %s in id order, and the total count.", plural, pluralWords)
	g.p("func (s *Server) List%s(ctx context.Context, req gen.List%sRequestObject) (gen.List%sResponseObject, error) {", plural, plural, plural)
	guard("List"+plural, false)
	g.p("limit, offset, err := page(req.Params.Limit, req.Params.Offset)")
	g.p("if err != nil {")
	g.p("return nil, err")
	g.p("}")
	if rc.spec.Owned {
		g.p("rows, err := s.Queries.List%s(ctx, store.List%sParams{TenantID: user.TenantID, RowLimit: limit, RowOffset: offset})", plural, plural)
	} else {
		g.p("rows, err := s.Queries.List%s(ctx, store.List%sParams{RowLimit: limit, RowOffset: offset})", plural, plural)
	}
	g.p("if err != nil {")
	g.p("return nil, err")
	g.p("}")
	g.p("// Each row carries the total. A page past the last row has no row, so")
	g.p("// it counts the rows itself.")
	g.p("var total int64")
	g.p("if len(rows) > 0 {")
	g.p("total = rows[0].Total")
	g.p("} else if offset > 0 {")
	if rc.spec.Owned {
		g.p("total, err = s.Queries.Count%s(ctx, user.TenantID)", plural)
	} else {
		g.p("total, err = s.Queries.Count%s(ctx)", plural)
	}
	g.p("if err != nil {")
	g.p("return nil, err")
	g.p("}")
	g.p("}")
	g.p("items := make([]gen.%s, 0, len(rows))", rc.item)
	g.p("for _, row := range rows {")
	if withErr {
		g.p("item, err := %sFromStore(row.%s)", rc.conv, rc.row)
		g.p("if err != nil {")
		g.p("return nil, err")
		g.p("}")
		g.p("items = append(items, item)")
	} else {
		g.p("items = append(items, %sFromStore(row.%s))", rc.conv, rc.row)
	}
	g.p("}")
	g.p("return gen.List%s200JSONResponse{Items: items, Total: total}, nil", plural)
	g.p("}")
	g.p("")

	g.p("// Create%s inserts a %s.", singular, words)
	g.p("func (s *Server) Create%s(ctx context.Context, req gen.Create%sRequestObject) (gen.Create%sResponseObject, error) {", singular, singular, singular)
	guard("Create"+singular, true)
	g.p("params, err := %sParams(*req.Body)", rc.conv)
	g.p("if err != nil {")
	g.p("return nil, err")
	g.p("}")
	if rc.spec.Owned {
		g.p("params.TenantID = user.TenantID")
		g.p("params.UserID = user.ID")
	}
	if rc.spec.Audit.On || rc.spec.Live {
		if rc.spec.Live {
			g.p("var item gen.%s", rc.item)
		}
		g.p("var row store.%s", rc.row)
		g.p("err = %s(ctx, s.DB, func(tx pgx.Tx) error {", liveTx(rc.spec))
		g.p("var err error")
		g.p("row, err = s.Queries.WithTx(tx).Create%s(ctx, params)", singular)
		if rc.spec.Live {
			rc.liveUpsert(g, withErr)
		} else {
			g.p("return err")
		}
		g.p("})")
	} else {
		g.p("row, err := s.Queries.Create%s(ctx, params)", singular)
	}
	rc.writeError(g)
	if rc.spec.Live {
		g.p("return gen.Create%s201JSONResponse(item), nil", singular)
	} else {
		convert("gen.Create" + singular + "201JSONResponse")
	}
	g.p("}")
	g.p("")

	g.p("// Get%s returns one %s.", singular, words)
	g.p("func (s *Server) Get%s(ctx context.Context, req gen.Get%sRequestObject) (gen.Get%sResponseObject, error) {", singular, singular, singular)
	guard("Get"+singular, false)
	if rc.spec.Owned {
		g.p("row, err := s.Queries.Get%s(ctx, store.Get%sParams{ID: req.Id, TenantID: user.TenantID})", singular, singular)
	} else {
		g.p("row, err := s.Queries.Get%s(ctx, req.Id)", singular)
	}
	g.p("if err != nil {")
	g.p("return nil, err")
	g.p("}")
	convert("gen.Get" + singular + "200JSONResponse")
	g.p("}")
	g.p("")

	g.p("// Update%s replaces every writable field of a %s.", singular, words)
	g.p("func (s *Server) Update%s(ctx context.Context, req gen.Update%sRequestObject) (gen.Update%sResponseObject, error) {", singular, singular, singular)
	guard("Update"+singular, true)
	g.p("params, err := %sParams(*req.Body)", rc.conv)
	g.p("if err != nil {")
	g.p("return nil, err")
	g.p("}")
	if rc.spec.Audit.On || rc.spec.Live {
		if rc.spec.Live {
			g.p("var item gen.%s", rc.item)
		}
		g.p("var row store.%s", rc.row)
		g.p("err = %s(ctx, s.DB, func(tx pgx.Tx) error {", liveTx(rc.spec))
		g.p("var err error")
		g.p("row, err = s.Queries.WithTx(tx).Update%s(ctx, store.Update%sParams{", singular, singular)
	} else {
		g.p("row, err := s.Queries.Update%s(ctx, store.Update%sParams{", singular, singular)
	}
	g.p("ID: req.Id,")
	if rc.spec.Owned {
		g.p("TenantID: user.TenantID,")
	}
	for _, f := range rc.fields {
		if single {
			g.p("%s: params,", f.store)
		} else {
			g.p("%s: params.%s,", f.store, f.store)
		}
	}
	g.p("})")
	if rc.spec.Audit.On || rc.spec.Live {
		if rc.spec.Live {
			rc.liveUpsert(g, withErr)
		} else {
			g.p("return err")
		}
		g.p("})")
	}
	rc.writeError(g)
	if rc.spec.Live {
		g.p("return gen.Update%s200JSONResponse(item), nil", singular)
	} else {
		convert("gen.Update" + singular + "200JSONResponse")
	}
	g.p("}")
	g.p("")

	g.p("// Delete%s deletes a %s.", singular, words)
	g.p("func (s *Server) Delete%s(ctx context.Context, req gen.Delete%sRequestObject) (gen.Delete%sResponseObject, error) {", singular, singular, singular)
	guard("Delete"+singular, true)
	query := "s.Queries"
	assign := ":="
	if rc.spec.Audit.On || rc.spec.Live {
		g.p("var deleted int64")
		g.p("err := %s(ctx, s.DB, func(tx pgx.Tx) error {", liveTx(rc.spec))
		g.p("var err error")
		query = "s.Queries.WithTx(tx)"
		assign = "="
	}
	if rc.spec.Owned {
		g.p("deleted, err %s %s.Delete%s(ctx, store.Delete%sParams{ID: req.Id, TenantID: user.TenantID})", assign, query, singular, singular)
	} else {
		g.p("deleted, err %s %s.Delete%s(ctx, req.Id)", assign, query, singular)
	}
	if rc.spec.Audit.On || rc.spec.Live {
		if rc.spec.Live {
			g.p("if err != nil {return err}")
			g.p("if deleted > 0 {return live.Publish(ctx, tx, %s, live.Delete(strconv.FormatInt(req.Id, 10)))}", liveKey(rc.spec))
			g.p("return nil")
		} else {
			g.p("return err")
		}
		g.p("})")
	}
	g.p("if err != nil {")
	g.p("return nil, err")
	g.p("}")

	g.p("if deleted == 0 {")
	g.p("return nil, errNotFound")
	g.p("}")
	g.p("return gen.Delete%s204Response{}, nil", singular)
	g.p("}")
	rc.refError(g)
	return g.bytes()
}

// operatorDetail is the problem detail of a write to a shared resource by a
// user who is not an operator (ADR 0043 section 5.7).
func operatorDetail(spec Spec) string {
	return "Only an operator can change " + strings.ReplaceAll(spec.Name.PluralSnake(), "_", " ") + ". Try: ask an operator of this app."
}

// writeError writes the error check after a create or update query.
func (rc resourceCode) writeError(g *goFile) {
	g.p("if err != nil {")
	if len(rc.spec.tenantRefs) > 0 {
		g.p("return nil, %sRefError(err)", rc.conv)
	} else {
		g.p("return nil, err")
	}
	g.p("}")
}

// refError writes the function that turns a broken tenant reference into a
// field error. PostgreSQL checks the reference in the write statement itself,
// so the check needs no extra query.
func (rc resourceCode) refError(g *goFile) {
	if len(rc.spec.tenantRefs) == 0 {
		return
	}
	table := rc.spec.Name.Table()
	g.p("")
	g.p("// %sRefError gives the field error of a reference to a row that does not", rc.conv)
	g.p("// exist or that belongs to another tenant. Both break the same foreign key,")
	g.p("// so the answer does not show that the row of another tenant exists.")
	g.p("func %sRefError(err error) error {", rc.conv)
	g.p("var pgErr *pgconn.PgError")
	g.p("if !errors.As(err, &pgErr) || pgErr.Code != \"23503\" { // foreign_key_violation")
	g.p("return err")
	g.p("}")
	g.p("switch pgErr.ConstraintName {")
	for _, r := range rc.spec.tenantRefs {
		g.p("case %q:", r.constraint(table))
		g.p("return invalid([]httpx.FieldError{{Field: %q, Message: %q}})", r.Column, refMessage)
	}
	g.p("}")
	g.p("return err")
	g.p("}")
}

// sample returns a JSON value for f. The second sample differs from the
// first, and it is null for a nullable field. parentVar names the Go
// variable that holds the id of a referenced row.
func sample(f field, second bool, parentVar string) string {
	if second && f.Nullable {
		return "null"
	}
	pick := func(a, b string) string {
		if second {
			return b
		}
		return a
	}
	switch f.Type.Name {
	case "string", "text":
		return pick(fmt.Sprintf("%q", strings.ReplaceAll(f.col, "_", " ")+" 1"), fmt.Sprintf("%q", strings.ReplaceAll(f.col, "_", " ")+" 2"))
	case "int", "bigint":
		return pick("1", "2")
	case "bool":
		return pick("true", "false")
	case "float":
		return pick("1.5", "2.5")
	case "decimal":
		return pick(`"1.5"`, `"2.25"`)
	case "time":
		return pick(`"2026-01-02T03:04:05Z"`, `"2026-02-03T04:05:06Z"`)
	case "date":
		return pick(`"2026-01-02"`, `"2026-02-03"`)
	case "uuid":
		return pick(`"00000000-0000-4000-8000-000000000001"`, `"00000000-0000-4000-8000-000000000002"`)
	case "json":
		return pick(`{"key": "value 1"}`, `{"key": "value 2"}`)
	case "enum":
		return pick(fmt.Sprintf("%q", f.Type.Enum[0]), fmt.Sprintf("%q", f.Type.Enum[len(f.Type.Enum)-1]))
	case "ref":
		if parentVar == "" {
			return "null"
		}
		return "%d"
	}
	return "null"
}

// badSample returns a JSON value of the wrong type for f.
func badSample(f field) string {
	if f.Type.GoAPI == "string" {
		return "42"
	}
	return `"not valid"`
}

// handlersTestGo renders api/internal/handlers/<plural>_test.go.
func (rc resourceCode) handlersTestGo(parents []parentInsert) ([]byte, error) {
	n := rc.spec.Name
	plural := n.PluralPascal()
	base := "/api/" + n.PluralSnake()
	g := &goFile{pkg: "handlers_test", local: rc.imports()}

	parentVars := map[string]string{}
	for _, f := range rc.fields {
		if f.Type.Ref == "" || f.Type.Ref == n.Snake() {
			continue
		}
		parent, _ := fields.ParseName(f.Type.Ref)
		parentVars[parent.Table()] = parent.Camel() + "ID"
	}
	// tenant reports whether the test gives the rows of a parent table to a
	// tenant, and userParent whether a parent row needs its maker.
	tenant, userParent := map[string]bool{}, false
	for _, p := range parents {
		tenant[p.Table] = p.Tenant()
		userParent = userParent || len(p.Args) > 0
	}
	// otherVars name the rows of tenant B. Tenant B reuses the rows of
	// tables without a tenant.
	refChecks := rc.spec.Owned && len(rc.spec.tenantRefs) > 0
	otherVars := map[string]string{}
	for table, v := range parentVars {
		otherVars[table] = v
		if tenant[table] {
			otherVars[table] = "other" + strings.ToUpper(v[:1]) + v[1:]
		}
	}
	// bodyText returns a Go string expression with a JSON body. vars name
	// the referenced rows. When col is set, its value is the Go expression
	// value.
	bodyText := func(second bool, vars map[string]string, col, value string) string {
		var parts, args []string
		for _, f := range rc.fields {
			v := ""
			switch {
			case f.col == col:
				v = "%d"
				args = append(args, value)
			case f.Type.Ref != "":
				parent, _ := fields.ParseName(f.Type.Ref)
				v = sample(f, second, vars[parent.Table()])
				if v == "%d" {
					args = append(args, vars[parent.Table()])
				}
			default:
				v = sample(f, second, "")
			}
			parts = append(parts, fmt.Sprintf("%q: %s", f.col, v))
		}
		text := "{" + strings.Join(parts, ", ") + "}"
		if len(args) == 0 {
			return "`" + text + "`"
		}
		return "fmt.Sprintf(`" + text + "`, " + strings.Join(args, ", ") + ")"
	}
	bodyExpr := func(second bool) string {
		return "strings.NewReader(" + bodyText(second, parentVars, "", "") + ")"
	}
	// changed is the first field whose two samples differ. Ref fields keep
	// the same row.
	var changed *field
	for i, f := range rc.fields {
		if f.Type.Ref == "" && sample(f, false, "") != sample(f, true, "") {
			changed = &rc.fields[i]
			break
		}
	}

	g.p("func Test%sCRUD(t *testing.T) {", plural)
	g.p("t.Parallel()")
	if rc.spec.Live {
		g.p("if os.Getenv(\"DATABASE_URL\")==\"\" {t.Skip(\"DATABASE_URL is required for live events\")}")
	} else if rc.spec.Audit.On {
		g.p("if os.Getenv(\"DATABASE_URL\")==\"\" {t.Skip(\"DATABASE_URL is required for audit events\")}")
	}
	if rc.spec.Owned || rc.spec.Shared {
		g.p("pool := testkit.DBWithMigrations(t, migrations.FS, testkit.WithKitMigrations(kitmigrations.FS))")
	} else {
		g.p("pool := testkit.DBWithMigrations(t, migrations.FS)")
	}
	g.p("handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {")
	g.p("routes.Register(mux, routes.Deps{DB: pool})")
	g.p("})).Handler()")
	if rc.spec.Audit.On {
		g.p("historyBase := handler")
		g.p("actorBase := handler")
		g.p("handler = http.HandlerFunc(func(w http.ResponseWriter,r *http.Request) {")
		g.p("u,_ := auth.UserFrom(r.Context())")
		g.p("actorBase.ServeHTTP(w,r.WithContext(authsink.ActorContext(r.Context(),u)))")
		g.p("})")
	}
	if rc.spec.Owned {
		// The users and tenants of the kit fixture (ADR 0043 section 5.8).
		g.p("fixture := authtest.TwoTenants(t, pool, roles.Set)")
		g.p("userA, userB := fixture.AdminA, fixture.AdminB")
		switch {
		case rc.spec.Audit.On:
			g.p("userA.Role, userB.Role = %q, %q", rc.auditTestRole(), rc.auditTestRole())
		case len(rc.spec.Roles) > 0:
			role := "roles." + project.RoleConst(rc.spec.Roles[0])
			g.p("userA.Role, userB.Role = %s, %s", role, role)
		}
		g.p("other := authtest.AsUser(handler, userB)")
		g.p("handler = authtest.AsUser(handler, userA)")
	}
	if !rc.spec.Owned && (rc.spec.Shared || userParent) {
		g.p("var userA int64")
		g.p("if err := pool.QueryRow(t.Context(), `INSERT INTO users (email, password_hash) VALUES ('owner-a@example.com', 'test-hash-a') RETURNING id`).Scan(&userA); err != nil {")
		g.p("t.Fatalf(\"insert user A: %%v\", err)")
		g.p("}")
	}
	if rc.spec.Shared {
		// Only an operator changes a shared resource (ADR 0043 section 5.7).
		switch {
		case rc.spec.Audit.On:
			g.p(`handler = authtest.AsUser(handler,auth.User{ID:userA,Email:"owner-a@example.com",Role:%q,Operator:true})`, rc.auditTestRole())
		case len(rc.spec.Roles) > 0:
			g.p("handler = authtest.AsUser(handler, auth.User{ID: userA, Role: roles.%s, Operator: true})", project.RoleConst(rc.spec.Roles[0]))
		default:
			g.p("handler = authtest.AsOperator(handler, userA, 0)")
		}
	}
	if len(parents) > 0 {
		g.p("")
		g.p("// Rows that the %s refer to.", strings.ReplaceAll(n.PluralSnake(), "_", " "))
	}
	insertParents := func(user string, vars map[string]string, onlyTenant bool) {
		for _, p := range parents {
			if onlyTenant && !p.Tenant() {
				continue
			}
			args := ""
			for _, arg := range p.Args {
				switch arg {
				case "user":
					args += ", " + rc.userID(user)
				case "tenant":
					args += ", " + user + ".TenantID"
				}
			}
			if v, ok := vars[p.Table]; ok {
				g.p("var %s int64", v)
				g.p("if err := pool.QueryRow(t.Context(), `%s RETURNING id`%s).Scan(&%s); err != nil {", p.SQL, args, v)
			} else {
				g.p("if _, err := pool.Exec(t.Context(), `%s`%s); err != nil {", p.SQL, args)
			}
			g.p("t.Fatalf(\"insert a row into %s: %%v\", err)", p.Table)
			g.p("}")
		}
	}
	if rc.spec.Live && rc.spec.Shared {
		g.p("var userB int64")
		g.p("if err := pool.QueryRow(t.Context(), `INSERT INTO users (email, password_hash) VALUES ('live-b@example.com', 'test-hash-b') RETURNING id`).Scan(&userB); err != nil {t.Fatal(err)}")
	}
	insertParents("userA", parentVars, false)
	if refChecks && len(otherVars) > 0 {
		g.p("")
		g.p("// Rows of tenant B. A tenant reference needs a row of the same tenant.")
		insertParents("userB", otherVars, true)
	}
	g.p("")
	g.p("rec := testkit.Do(t, handler, http.MethodPost, %q, %s)", base, bodyExpr(false))
	g.p("if rec.Code != http.StatusCreated {")
	g.p("t.Fatalf(\"create: status %%d, want %%d\\n%%s\", rec.Code, http.StatusCreated, rec.Body)")
	g.p("}")
	g.p("created := testkit.DecodeJSON[gen.%s](t, rec)", rc.item)
	g.p("path := fmt.Sprintf(\"%s/%%d\", created.Id)", base)
	if rc.spec.Audit.On {
		rc.auditSnapshot(g, "before")
	}

	if rc.spec.Owned {
		g.p("for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {")
		g.p("var body io.Reader")
		g.p("if method == http.MethodPut { body = %s }", bodyExpr(true))
		g.p("rec := testkit.Do(t, other, method, path, body)")
		g.p("if rec.Code != http.StatusNotFound { t.Fatalf(\"other user %%s: status %%d, want 404: %%s\", method, rec.Code, rec.Body) }")
		g.p("}")
		g.p("rec = testkit.Do(t, other, http.MethodGet, %q, nil)", base)
		g.p("if rec.Code != http.StatusOK { t.Fatalf(\"other user list: status %%d: %%s\", rec.Code, rec.Body) }")
		g.p("otherList := testkit.DecodeJSON[gen.%sList](t, rec)", rc.item)
		g.p("if otherList.Total != 0 || len(otherList.Items) != 0 { t.Fatalf(\"other user list: got %%+v, want empty\", otherList) }")
	}
	if refChecks {
		rc.tenantRefTest(g, base, bodyText, parentVars, otherVars)
	}

	g.p("")
	g.p("rec = testkit.Do(t, handler, http.MethodGet, path, nil)")
	g.p("if rec.Code != http.StatusOK {")
	g.p("t.Fatalf(\"get: status %%d, want %%d\\n%%s\", rec.Code, http.StatusOK, rec.Body)")
	g.p("}")
	g.p("if got := testkit.DecodeJSON[gen.%s](t, rec); !reflect.DeepEqual(got, created) {", rc.item)
	g.p("t.Fatalf(\"get: got %%+v, want %%+v\", got, created)")
	g.p("}")
	g.p("")
	g.p("rec = testkit.Do(t, handler, http.MethodGet, %q, nil)", base+"?limit=10")
	g.p("if rec.Code != http.StatusOK {")
	g.p("t.Fatalf(\"list: status %%d, want %%d\\n%%s\", rec.Code, http.StatusOK, rec.Body)")
	g.p("}")
	g.p("list := testkit.DecodeJSON[gen.%sList](t, rec)", rc.item)
	g.p("if list.Total != 1 || len(list.Items) != 1 || !reflect.DeepEqual(list.Items[0], created) {")
	g.p("t.Fatalf(\"list: got %%+v, want one item %%+v\", list, created)")
	g.p("}")
	g.p("// A page past the last row still has the total.")
	g.p("rec = testkit.Do(t, handler, http.MethodGet, %q, nil)", base+"?offset=1")
	g.p("if past := testkit.DecodeJSON[gen.%sList](t, rec); rec.Code != http.StatusOK || past.Total != 1 || len(past.Items) != 0 {", rc.item)
	g.p("t.Fatalf(\"list past the end: status %%d, got %%+v, want total 1 and no items\", rec.Code, past)")
	g.p("}")
	g.p("")
	g.p("rec = testkit.Do(t, handler, http.MethodPut, path, %s)", bodyExpr(true))
	g.p("if rec.Code != http.StatusOK {")
	g.p("t.Fatalf(\"update: status %%d, want %%d\\n%%s\", rec.Code, http.StatusOK, rec.Body)")
	g.p("}")
	g.p("updated := testkit.DecodeJSON[gen.%s](t, rec)", rc.item)
	if rc.spec.Audit.On {
		rc.auditSnapshot(g, "after")
	}
	if changed != nil {
		g.p("if updated.Id != created.Id || reflect.DeepEqual(updated.%s, created.%s) {", changed.api, changed.api)
		g.p("t.Fatalf(\"update: got %%+v, want a new %s\", updated)", changed.col)
	} else {
		g.p("if updated.Id != created.Id {")
		g.p("t.Fatalf(\"update: got id %%d, want %%d\", updated.Id, created.Id)")
	}
	g.p("}")
	g.p("rec = testkit.Do(t, handler, http.MethodGet, path, nil)")
	g.p("if got := testkit.DecodeJSON[gen.%s](t, rec); !reflect.DeepEqual(got, updated) {", rc.item)
	g.p("t.Fatalf(\"get after update: got %%+v, want %%+v\", got, updated)")
	g.p("}")
	g.p("")
	g.p("rec = testkit.Do(t, handler, http.MethodDelete, path, nil)")
	g.p("if rec.Code != http.StatusNoContent {")
	g.p("t.Fatalf(\"delete: status %%d, want %%d\\n%%s\", rec.Code, http.StatusNoContent, rec.Body)")
	g.p("}")
	if rc.spec.Live {
		key := fmt.Sprintf("live.SharedKey(%q)", rc.spec.Name.PluralSnake())
		otherKey := fmt.Sprintf("live.OwnedKey(%q, %s)", rc.spec.Name.PluralSnake(), rc.userID("userB"))
		if rc.spec.Owned {
			// The feed of a tenant resource has one key for each tenant.
			key = fmt.Sprintf("live.TenantKey(%q, userA.TenantID)", rc.spec.Name.PluralSnake())
			otherKey = fmt.Sprintf("live.TenantKey(%q, userB.TenantID)", rc.spec.Name.PluralSnake())
		}
		g.p("var published int64")
		g.p("if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM live_outbox WHERE feed = $1`, string(%s)).Scan(&published); err != nil {t.Fatal(err)}", key)
		g.p("if published != 3 {t.Fatalf(\"live patches = %%d, want 3\",published)}")
		g.p("if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM live_outbox WHERE feed = $1`, string(%s)).Scan(&published); err != nil {t.Fatal(err)}", otherKey)
		wantOther := 0
		if refChecks { // The tenant reference checks create one row for user B.
			wantOther = 1
		}
		g.p("if published != %d {t.Fatalf(\"other user live patches = %%d, want %d\",published)}", wantOther, wantOther)
	}
	g.p("rec = testkit.Do(t, handler, http.MethodGet, path, nil)")
	g.p("if rec.Code != http.StatusNotFound {")
	g.p("t.Fatalf(\"get after delete: status %%d, want %%d\\n%%s\", rec.Code, http.StatusNotFound, rec.Body)")
	g.p("}")
	if refChecks {
		rc.tenantDeleteTest(g, parents, parentVars)
	}
	if rc.spec.Audit.On {
		updated := changed != nil
		for _, f := range rc.fields {
			if f.Type.Ref != "" && f.Nullable {
				parent, _ := fields.ParseName(f.Type.Ref)
				updated = updated || parentVars[parent.Table()] != ""
			}
		}
		rc.auditCRUDAssertions(g, updated)
	}
	g.p("}")
	g.p("")

	first := rc.fields[0]
	g.p("func Test%sRejectsBadInput(t *testing.T) {", plural)
	g.p("t.Parallel()")
	g.p("// These requests fail before a query runs, so they need no database.")
	g.p("handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {")
	g.p("routes.Register(mux, routes.Deps{})")
	g.p("})).Handler()")
	rc.signedIn(g)
	g.p("tests := []struct {")
	g.p("name, method, path, body string")
	g.p("status int")
	g.p("}{")
	g.p("{\"wrong type\", http.MethodPost, %q, `{%q: %s}`, http.StatusUnprocessableEntity},", base, first.col, badSample(first))
	g.p("{\"not JSON\", http.MethodPost, %q, `{`, http.StatusBadRequest},", base)
	g.p("{\"body null\", http.MethodPost, %q, `null`, http.StatusUnprocessableEntity},", base)
	for _, method := range []string{"Post", "Put"} {
		path := base
		if method == "Put" {
			path += "/1"
		}
		g.p("{\"%s case variant\", http.Method%s, %q, %q, http.StatusBadRequest},", method, method, path, fmt.Sprintf(`{%q:null}`, strings.ToUpper(first.col)))
		g.p("{\"%s duplicate name\", http.Method%s, %q, %q, http.StatusBadRequest},", method, method, path, fmt.Sprintf(`{%q:null,%q:null}`, first.col, first.col))
		g.p("{\"%s unknown member\", http.Method%s, %q, `{\"id\":1}`, http.StatusBadRequest},", method, method, path)
		g.p("{\"%s invalid UTF-8\", http.Method%s, %q, %q, http.StatusBadRequest},", method, method, path, fmt.Sprintf("{%q:\"\xff\"}", first.col))
	}
	g.p("{\"bad id\", http.MethodGet, %q, \"\", http.StatusBadRequest},", base+"/abc")
	g.p("{\"limit too large\", http.MethodGet, %q, \"\", http.StatusUnprocessableEntity},", base+"?limit=201")
	if rc.boundedOffset {
		g.p("{\"offset too large\", http.MethodGet, %q, \"\", http.StatusUnprocessableEntity},", base+"?offset=10001")
	}
	g.p("}")
	g.p("for _, tc := range tests {")
	g.p("t.Run(tc.name, func(t *testing.T) {")
	g.p("t.Parallel()")
	g.p("var body io.Reader")
	g.p("if tc.body != \"\" {")
	g.p("body = strings.NewReader(tc.body)")
	g.p("}")
	g.p("rec := testkit.Do(t, handler, tc.method, tc.path, body)")
	g.p("if rec.Code != tc.status {")
	g.p("t.Fatalf(\"status %%d, want %%d\\n%%s\", rec.Code, tc.status, rec.Body)")
	g.p("}")
	g.p("if got := rec.Header().Get(\"Content-Type\"); got != \"application/problem+json\" {")
	g.p("t.Fatalf(\"Content-Type %%q, want application/problem+json\", got)")
	g.p("}")
	g.p("})")
	g.p("}")
	g.p("}")
	if rc.spec.Audit.On {
		rc.historyGuardTests(g, base)
	}
	rc.requiredFieldsTest(g, base)
	rc.jsonBodyTest(g, base)
	if rc.newServer {
		rc.responseErrorsTest(g, base)
	}
	if rc.spec.Owned || rc.spec.Shared {
		rc.authenticationTest(g, base)
	}
	if rc.spec.Shared {
		rc.operatorTest(g, base, rc.validBody())
	}
	if len(rc.spec.Roles) > 0 {
		rc.roleTest(g, base, rc.validBody())
	}
	source, err := g.bytes()
	if err != nil {
		return nil, err
	}
	if rc.spec.Owned || rc.spec.Shared {
		source = withKitMigrations(source, rc.module)
	}
	return source, nil
}

// requiredFieldsTest tests presence through the complete generated HTTP stack.
func (rc resourceCode) requiredFieldsTest(g *goFile, base string) {
	var required []string
	for _, f := range rc.fields {
		if !f.Nullable {
			required = append(required, f.col)
		}
	}
	if len(required) == 0 {
		return
	}
	sort.Strings(required)
	// Each individual case supplies valid values for every other field.
	body := func(changed string, null bool) string {
		var parts []string
		for _, f := range rc.fields {
			value := sample(f, false, "")
			if f.Type.Ref != "" && !f.Nullable {
				value = "1"
			}
			if f.col == changed {
				if !null {
					continue
				}
				value = "null"
			}
			parts = append(parts, fmt.Sprintf("%q: %s", f.col, value))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	g.p("")
	g.p("func Test%sRequiresFields(t *testing.T) {", rc.spec.Name.PluralPascal())
	g.p("t.Parallel()")
	g.p("handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {")
	g.p("routes.Register(mux, routes.Deps{})")
	g.p("})).Handler()")
	rc.signedIn(g)
	g.p("tests := []struct {")
	g.p("name, body string")
	g.p("want []httpx.FieldError")
	g.p("}{")
	emit := func(name, body string, cols []string) {
		g.p("{%q, %q, []httpx.FieldError{", name, body)
		for _, col := range cols {
			g.p("{Field: %q, Message: \"is required\"},", col)
		}
		g.p("}},")
	}
	emit("missing all", "{}", required)
	for _, col := range required {
		emit("missing "+col, body(col, false), []string{col})
		emit("null "+col, body(col, true), []string{col})
	}
	g.p("}")
	g.p("for _, method := range []string{http.MethodPost, http.MethodPut} {")
	g.p("for _, tc := range tests {")
	g.p("t.Run(method+tc.name, func(t *testing.T) {")
	g.p("t.Parallel()")
	g.p("path := %q", base)
	g.p("if method == http.MethodPut { path += \"/1\" }")
	g.p("rec := testkit.Do(t, handler, method, path, strings.NewReader(tc.body))")
	g.p("if rec.Code != http.StatusUnprocessableEntity {")
	g.p("t.Fatalf(\"status %%d, want 422: %%s\", rec.Code, rec.Body)")
	g.p("}")
	g.p("if got := rec.Header().Get(\"Content-Type\"); got != \"application/problem+json\" {")
	g.p("t.Fatalf(\"Content-Type %%q, want application/problem+json\", got)")
	g.p("}")
	g.p("problem := testkit.DecodeJSON[httpx.Problem](t, rec)")
	g.p("if !reflect.DeepEqual(problem.Errors, tc.want) {")
	g.p("t.Fatalf(\"errors %%+v, want %%+v\", problem.Errors, tc.want)")
	g.p("}")
	g.p("})")
	g.p("}")
	g.p("}")
	g.p("}")
}

// authenticationTest checks every route without a signed-in user.
func (rc resourceCode) authenticationTest(g *goFile, base string) {
	g.p("func Test%sRequiresUser(t *testing.T) {", rc.spec.Name.PluralPascal())
	g.p("t.Parallel()")
	g.p("handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {")
	g.p("routes.Register(mux, routes.Deps{})")
	g.p("})).Handler()")
	g.p("tests := []struct { method, path string }{")
	for _, route := range []struct{ method, suffix string }{{"Get", ""}, {"Post", ""}, {"Get", "/1"}, {"Put", "/1"}, {"Delete", "/1"}, {"Get", "/abc"}, {"Get", "?limit=bad"}} {
		g.p("{http.Method%s, %q},", route.method, base+route.suffix)
	}
	g.p("}")
	g.p("for _, tc := range tests {")
	g.p("t.Run(tc.method+tc.path, func(t *testing.T) {")
	g.p("t.Parallel()")
	g.p("rec := testkit.Do(t, handler, tc.method, tc.path, strings.NewReader(\"{}\"))")
	g.p("if rec.Code != http.StatusUnauthorized { t.Fatalf(\"status %%d, want 401: %%s\", rec.Code, rec.Body) }")
	g.p("if got := rec.Header().Get(\"Content-Type\"); got != \"application/problem+json\" { t.Fatalf(\"Content-Type %%q, want application/problem+json\", got) }")
	g.p("if problem := testkit.DecodeJSON[httpx.Problem](t, rec); problem.Status != http.StatusUnauthorized { t.Fatalf(\"problem = %%+v\", problem) }")
	g.p("})")
	g.p("}")
	// Call strict methods directly to prove their defensive missing-user branch.
	g.p("server := handlers.NewServer(nil)")
	for _, op := range []string{"List", "Create", "Get", "Update", "Delete"} {
		name := rc.spec.Name.Pascal()
		if op == "List" {
			name = rc.spec.Name.PluralPascal()
		}
		g.p("t.Run(%q, func(t *testing.T) {", "strict "+op)
		g.p("response, err := server.%s%s(t.Context(), gen.%s%sRequestObject{})", op, name, op, name)
		g.p("if err != nil { t.Fatal(err) }")
		g.p("problem, ok := response.(gen.%s%s401ApplicationProblemPlusJSONResponse)", op, name)
		g.p("if !ok || problem.Status != http.StatusUnauthorized { t.Fatalf(\"response = %%+v, want 401 problem\", response) }")
		g.p("})")
	}
	g.p("}")
}

// validBody returns a JSON body that passes the request checks. A reference
// refers to the row 1.
func (rc resourceCode) validBody() string {
	var parts []string
	for _, f := range rc.fields {
		value := sample(f, false, "")
		if f.Type.Ref != "" && !f.Nullable {
			value = "1"
		}
		if value == "%d" {
			value = "1"
		}
		parts = append(parts, fmt.Sprintf("%q: %s", f.col, value))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// operatorTest checks that a member with the admin role cannot change a
// shared resource: each write needs an operator (ADR 0043 section 5.7).
func (rc resourceCode) operatorTest(g *goFile, base, body string) {
	g.p("")
	g.p("func Test%sWritesNeedOperator(t *testing.T) {", rc.spec.Name.PluralPascal())
	g.p("t.Parallel()")
	g.p("// The operator check runs before a query, so the test needs no database.")
	g.p("handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {")
	g.p("routes.Register(mux, routes.Deps{})")
	g.p("})).Handler()")
	g.p("handler = authtest.AsMember(handler, 1, 1, roles.Set.Admin)")
	g.p("tests := []struct { method, path, body string }{")
	for _, route := range []struct{ method, suffix, body string }{
		{"Post", "", body},
		{"Put", "/1", body},
		{"Delete", "/1", ""},
	} {
		g.p("{http.Method%s, %q, %q},", route.method, base+route.suffix, route.body)
	}
	g.p("}")
	g.p("for _, tc := range tests {")
	g.p("t.Run(tc.method+tc.path, func(t *testing.T) {")
	g.p("t.Parallel()")
	g.p("rec := testkit.Do(t, handler, tc.method, tc.path, strings.NewReader(tc.body))")
	g.p("if rec.Code != http.StatusForbidden { t.Fatalf(\"status %%d, want 403: %%s\", rec.Code, rec.Body) }")
	g.p("if problem := testkit.DecodeJSON[httpx.Problem](t, rec); problem.Detail != %q { t.Fatalf(\"problem = %%+v\", problem) }", operatorDetail(rc.spec))
	g.p("})")
	g.p("}")
	g.p("}")
}

// roleTest checks every CRUD operation with a role outside the allowed set.
func (rc resourceCode) roleTest(g *goFile, base, body string) {
	g.p("")
	g.p("func Test%sRejectsForbiddenRoles(t *testing.T) {", rc.spec.Name.PluralPascal())
	g.p("t.Parallel()")
	g.p("handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {")
	g.p("routes.Register(mux, routes.Deps{})")
	g.p("})).Handler()")
	if rc.spec.Owned {
		g.p("handler = authtest.AsMember(handler, 1, 1, %q)", rc.deniedRole)
	} else {
		g.p("handler = authtest.AsRole(handler, 1, %q)", rc.deniedRole)
	}
	g.p("tests := []struct { method, path, body string }{")
	for _, route := range []struct{ method, suffix, body string }{
		{"Get", "", ""},
		{"Post", "", body},
		{"Get", "/1", ""},
		{"Put", "/1", body},
		{"Delete", "/1", ""},
	} {
		g.p("{http.Method%s, %q, %q},", route.method, base+route.suffix, route.body)
	}
	g.p("}")
	g.p("for _, tc := range tests {")
	g.p("t.Run(tc.method+tc.path, func(t *testing.T) {")
	g.p("t.Parallel()")
	g.p("rec := testkit.Do(t, handler, tc.method, tc.path, strings.NewReader(tc.body))")
	g.p("if rec.Code != http.StatusForbidden { t.Fatalf(\"status %%d, want 403: %%s\", rec.Code, rec.Body) }")
	g.p("if got := rec.Header().Get(\"Content-Type\"); got != \"application/problem+json\" { t.Fatalf(\"Content-Type %%q, want application/problem+json\", got) }")
	g.p("})")
	g.p("}")
	g.p("}")
}

// userID returns the Go expression of the user ID in the variable v of the
// CRUD test: a tenant resource holds an auth.User, other resources an ID.
func (rc resourceCode) userID(v string) string {
	if rc.spec.Owned {
		return v + ".ID"
	}
	return v
}

// signedIn writes the user of a test whose requests fail before a query runs.
// A tenant resource needs an active tenant, and a role guard needs a role.
func (rc resourceCode) signedIn(g *goFile) {
	switch {
	case rc.spec.Owned && len(rc.spec.Roles) > 0:
		g.p("handler = authtest.AsMember(handler, 1, 1, roles.%s)", project.RoleConst(rc.spec.Roles[0]))
	case rc.spec.Owned:
		g.p("handler = authtest.AsUser(handler, auth.User{ID: 1, TenantID: 1})")
	case rc.spec.Shared && len(rc.spec.Roles) > 0:
		// An operator passes the write check of a shared resource.
		g.p("handler = authtest.AsUser(handler, auth.User{ID: 1, Role: roles.%s, Operator: true})", project.RoleConst(rc.spec.Roles[0]))
	case rc.spec.Shared:
		g.p("handler = authtest.AsOperator(handler, 1, 0)")
	case len(rc.spec.Roles) > 0:
		g.p("handler = authtest.AsRole(handler, 1, roles.%s)", project.RoleConst(rc.spec.Roles[0]))
	}
}
