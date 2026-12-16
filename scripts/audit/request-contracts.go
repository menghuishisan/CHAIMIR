// 校验 HTTP 请求的实际字段、ID 类型、媒体类型及 WebSocket 票据位置。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"
)

type requestMapping struct {
	module, name string
	operations   []string
	formFields   []string
}

var mappings = []requestMapping{
	{module: "teaching", name: "CourseRequest", operations: []string{"teachingCreateCourse", "teachingUpdateCourse"}},
	{module: "identity", name: "TenantConfigRequest", operations: []string{"identityUpdateTenantConfig"}},
	{module: "grade", name: "LevelConfigRequest", operations: []string{"gradeCreateLevelConfig", "gradeUpdateLevelConfig"}},
	{module: "grade", name: "WarningRulesRequest", operations: []string{"gradeUpdateWarningRules"}},
	{module: "teaching", name: "AssignmentRequest", operations: []string{"teachingCreateAssignment", "teachingUpdateAssignment"}},
	{module: "content", name: "uploadAttachment", operations: []string{"contentUploadAttachment"}, formFields: []string{"resource_id", "file"}},
	{module: "content", name: "BatchItemsRequest", operations: []string{"contentBatchItems"}},
	{module: "content", name: "SystemImportRequest", operations: []string{"contentSystemImport"}},
	{module: "experiment", name: "submitReport", operations: []string{"experimentSubmitReport"}, formFields: []string{"file"}},
	{module: "grade", name: "AppealDecisionRequest", operations: []string{"gradeAcceptAppeal", "gradeRejectAppeal"}},
	{module: "grade", name: "TranscriptBatchRequest", operations: []string{"gradeGenerateTranscriptBatch"}},
	{module: "grade", name: "RecomputeRequest", operations: []string{"gradeRecomputeStudentGrade"}},
	{module: "grade", name: "WarningScanRequest", operations: []string{"gradeScanWarnings"}},
	{module: "identity", name: "importPreview", operations: []string{"identityPreviewAccountImport"}, formFields: []string{"type", "file"}},
	{module: "identity", name: "importOrgPreview", operations: []string{"identityPreviewOrgImport"}, formFields: []string{"file"}},
	{module: "identity", name: "uploadLogo", operations: []string{"identityUploadTenantLogo"}, formFields: []string{"file"}},
	{module: "judge", name: "SubmitTaskRequest", operations: []string{"judgeSubmitTask"}},
	{module: "judge", name: "RejudgeBatchRequest", operations: []string{"judgeRejudgeBatch"}},
	{module: "judge", name: "FingerprintSimilarityRequest", operations: []string{"judgeSimilarity"}},
	{module: "notify", name: "SendRequest", operations: []string{"notifySend"}},
	{module: "notify", name: "PreferenceRequest", operations: []string{"notifyUpsertPreference"}},
	{module: "sim", name: "SubmitPackageRequest", operations: []string{"simSubmitPackage", "simUpdatePackage"}, formFields: []string{"code", "version", "name", "category", "scale_limit", "bundle"}},
	{module: "sim", name: "RejectReviewRequest", operations: []string{"simRejectReview"}},
	{module: "sim", name: "ReportActionRequest", operations: []string{"simReportAction"}},
	{module: "sim", name: "RecycleRequest", operations: []string{"simRecycleSessions"}},
	{module: "sim", name: "CreateShareRequest", operations: []string{"simShareSession"}},
	{module: "teaching", name: "uploadCourseCover", operations: []string{"teachingUploadCourseCover"}, formFields: []string{"file"}},
	{module: "teaching", name: "uploadLessonMaterial", operations: []string{"teachingUploadLessonMaterial"}, formFields: []string{"file"}},
	{module: "sandbox", name: "RuntimeImageRequest", operations: []string{"sandboxRegisterRuntimeImage"}},
	{module: "sandbox", name: "uploadPublicMaterial", operations: []string{"sandboxUploadPublicMaterial"}, formFields: []string{"file"}},
	{module: "teaching", name: "CloneCourseRequest", operations: []string{"teachingCloneCourse"}},
	{module: "teaching", name: "DraftRequest", operations: []string{"teachingSaveDraft"}},
	{module: "teaching", name: "GradeSubmissionRequest", operations: []string{"teachingGradeSubmission"}},
	{module: "teaching", name: "PinRequest", operations: []string{"teachingPinPost", "teachingPinAnnouncement"}},
}

type audit struct {
	root            string
	components      map[string]any
	webSocketRoutes map[string]bool
	types           map[string]*ast.StructType
	errors          []string
}

const webSocketTicketRef = "#/components/parameters/WebSocketTicketQuery"

func object(value any) map[string]any {
	result, _ := value.(map[string]any)
	return result
}

func (a *audit) fail(format string, values ...any) {
	a.errors = append(a.errors, fmt.Sprintf(format, values...))
}

func (a *audit) resolve(value any) map[string]any {
	current := object(value)
	seen := map[string]bool{}
	for current != nil {
		ref, ok := current["$ref"].(string)
		if !ok {
			return current
		}
		if !strings.HasPrefix(ref, "#/components/") || seen[ref] {
			a.fail("unsupported or cyclic local reference %q", ref)
			return nil
		}
		seen[ref] = true
		current = a.components
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/components/"), "/") {
			current = object(current[part])
		}
	}
	return nil
}

func (a *audit) readYAML(path string) (map[string]any, error) {
	data, err := os.ReadFile(filepath.Join(a.root, path))
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := yaml.UnmarshalStrict(data, &result); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return result, nil
}

func (a *audit) checkTicketScheme() {
	parameter := a.resolve(map[string]any{"$ref": webSocketTicketRef})
	scheme := object(object(a.components["securitySchemes"])["wsTicketAuth"])
	if parameter["name"] != "ticket" || parameter["in"] != "query" || parameter["required"] != true ||
		object(parameter["schema"])["type"] != "string" || scheme["type"] != "apiKey" ||
		scheme["name"] != parameter["name"] || scheme["in"] != parameter["in"] {
		a.fail("WebSocketTicketQuery and wsTicketAuth must describe the same required string query ticket")
	}
}

func (a *audit) checkRouteTicket(key, name string, op map[string]any) {
	ws := a.webSocketRoutes[key]
	delete(a.webSocketRoutes, key)
	parameters, _ := op["parameters"].([]any)
	ticketRefs, queryTickets, requiredTickets := 0, 0, 0
	for _, parameter := range parameters {
		if object(parameter)["$ref"] == webSocketTicketRef {
			ticketRefs++
		}
		p := a.resolve(parameter)
		if p["name"] == "ticket" && p["in"] == "query" {
			queryTickets++
			if p["required"] == true {
				requiredTickets++
			}
		}
	}
	security, _ := op["security"].([]any)
	wsAuth := false
	for _, item := range security {
		if _, ok := object(item)["wsTicketAuth"]; ok {
			wsAuth = true
		}
	}
	if ws {
		onlyTicketAuth := len(security) == 1 && wsAuth && len(object(security[0])) == 1
		if onlyTicketAuth {
			scopes, ok := object(security[0])["wsTicketAuth"].([]any)
			onlyTicketAuth = ok && len(scopes) == 0
		}
		if !onlyTicketAuth || ticketRefs != 1 || queryTickets != 1 {
			a.fail("%s (%s): WebSocketMiddleware requires only wsTicketAuth and one WebSocketTicketQuery reference", key, name)
		}
	} else if wsAuth || ticketRefs != 0 || requiredTickets != 0 && name != "identityCASCallback" {
		a.fail("%s (%s): WebSocket ticket declared without WebSocketMiddleware", key, name)
	}
}

func jsonFields(body *ast.StructType) map[string]ast.Expr {
	fields := map[string]ast.Expr{}
	for _, field := range body.Fields.List {
		if field.Tag == nil {
			continue
		}
		tag, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			continue
		}
		name := strings.Split(reflect.StructTag(tag).Get("json"), ",")[0]
		if name != "" && name != "-" {
			fields[name] = field.Type
		}
	}
	return fields
}

func (a *audit) schemaMatches(schema map[string]any, typ ast.Expr, module string) bool {
	schema = a.resolve(schema)
	if schema == nil {
		return false
	}
	switch value := typ.(type) {
	case *ast.StarExpr:
		return a.schemaMatches(schema, value.X, module)
	case *ast.ArrayType:
		return schema["type"] == "array" && a.schemaMatches(object(schema["items"]), value.Elt, module)
	case *ast.SelectorExpr:
		pkg, _ := value.X.(*ast.Ident)
		if pkg == nil {
			return false
		}
		if pkg.Name == "ids" && value.Sel.Name == "ID" {
			return schema["type"] == "string" && schema["pattern"] == "^[1-9][0-9]*$"
		}
		if pkg.Name == "time" && value.Sel.Name == "Time" {
			return schema["type"] == "string" && schema["format"] == "date-time"
		}
		return pkg.Name == "json" && value.Sel.Name == "RawMessage"
	case *ast.MapType:
		return schema["type"] == "object"
	case *ast.Ident:
		switch value.Name {
		case "string":
			return schema["type"] == "string"
		case "bool":
			return schema["type"] == "boolean"
		case "int", "int16", "int32", "int64":
			return schema["type"] == "integer"
		case "float64":
			return schema["type"] == "number"
		}
		if nested := a.types[module+":"+value.Name]; nested != nil {
			return a.fieldsMatch(schema, jsonFields(nested), module)
		}
	}
	return false
}

func (a *audit) fieldsMatch(schema map[string]any, fields map[string]ast.Expr, module string) bool {
	if alternatives, ok := schema["oneOf"].([]any); ok {
		seen := map[string]bool{}
		for _, alternative := range alternatives {
			branch := a.resolve(alternative)
			if branch["type"] != "object" || branch["additionalProperties"] != false {
				return false
			}
			for name, property := range object(branch["properties"]) {
				typ := fields[name]
				if typ == nil || !a.schemaMatches(object(property), typ, module) {
					return false
				}
				seen[name] = true
			}
		}
		return len(alternatives) > 0 && len(seen) == len(fields)
	}
	properties := object(schema["properties"])
	if schema["type"] != "object" || schema["additionalProperties"] != false || len(properties) != len(fields) {
		return false
	}
	for name, typ := range fields {
		if !a.schemaMatches(object(properties[name]), typ, module) {
			return false
		}
	}
	return true
}

func formInputs(fn *ast.FuncDecl) []string {
	var fields []string
	for node := range ast.Preorder(fn.Body) {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			continue
		}
		method, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || len(call.Args) == 0 {
			continue
		}
		receiver, ok := method.X.(*ast.Ident)
		if !ok {
			continue
		}
		switch {
		case receiver.Name == "httpx" && method.Sel.Name == "BindFile":
			fields = append(fields, "file")
		case receiver.Name == "c" && (method.Sel.Name == "PostForm" || method.Sel.Name == "FormFile"):
			if field, ok := call.Args[0].(*ast.BasicLit); ok && field.Kind == token.STRING {
				name, _ := strconv.Unquote(field.Value)
				fields = append(fields, name)
			}
		}
	}
	slices.Sort(fields)
	return slices.Compact(fields)
}

func (a *audit) run() error {
	root, err := a.readYAML("backend/api/openapi.yaml")
	if err != nil {
		return err
	}
	a.components = object(root["components"])
	modules := filepath.Join(a.root, "backend/internal/modules")
	formHandlers := map[string][]string{}
	if err := filepath.WalkDir(modules, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "internal" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		module := filepath.Base(filepath.Dir(path))
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && strings.HasPrefix(entry.Name(), "api") && fn.Recv != nil {
				formHandlers[module+":"+fn.Name.Name] = formInputs(fn)
			}
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				typ, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if body, ok := typ.Type.(*ast.StructType); ok {
					a.types[module+":"+typ.Name.Name] = body
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	operations := map[string]map[string]any{}
	files, err := filepath.Glob(filepath.Join(a.root, "backend/api/paths/*.yaml"))
	if err != nil {
		return err
	}
	for _, file := range files {
		rel, err := filepath.Rel(a.root, file)
		if err != nil {
			return err
		}
		paths, err := a.readYAML(rel)
		if err != nil {
			return err
		}
		for path, value := range paths {
			for method, value := range object(value) {
				op := object(value)
				name, _ := op["operationId"].(string)
				if name == "" {
					continue
				}
				if operations[name] != nil {
					a.fail("duplicate operationId %s", name)
				}
				operations[name] = op
				a.checkRouteTicket(strings.ToUpper(method)+" "+path, name, op)
			}
		}
	}
	for key := range a.webSocketRoutes {
		a.fail("%s: WebSocketMiddleware route has no matching OpenAPI operationId", key)
	}
	a.checkTicketScheme()
	for _, name := range []string{"adminExportAudit", "teachingExportGrades"} {
		if op := operations[name]; op == nil || op["requestBody"] != nil {
			a.fail("%s: export GET must not accept internal task input as request body", name)
		}
	}
	for _, mapping := range mappings {
		key := mapping.module + ":" + mapping.name
		body := a.types[key]
		var fields map[string]ast.Expr
		if body != nil {
			fields = jsonFields(body)
		} else if mapping.formFields != nil {
			want := slices.Clone(mapping.formFields)
			slices.Sort(want)
			if !slices.Equal(formHandlers[key], want) {
				a.fail("%s: actual form fields %v differ from %v", key, formHandlers[key], want)
			}
		} else {
			a.fail("missing DTO %s", key)
			continue
		}
		for name, typ := range fields {
			// request_id 是业务幂等来源标识，不是雪花 ID。
			if mapping.module == "notify" && name == "request_id" {
				continue
			}
			if !strings.HasSuffix(name, "_id") && !strings.HasSuffix(name, "_ids") && !(mapping.module == "notify" && name == "receivers") {
				continue
			}
			if array, ok := typ.(*ast.ArrayType); ok {
				typ = array.Elt
			}
			selector, ok := typ.(*ast.SelectorExpr)
			if !ok {
				a.fail("%s.%s: public IDs must use ids.ID", key, name)
				continue
			}
			pkg, _ := selector.X.(*ast.Ident)
			if pkg == nil || pkg.Name != "ids" || selector.Sel.Name != "ID" {
				a.fail("%s.%s: public IDs must use ids.ID", key, name)
			}
		}
		if mapping.module == "sim" && mapping.name == "RecycleRequest" {
			if fields["tenant_id"] != nil || fields["source_ref"] != nil {
				a.fail("%s: signed identity must not be accepted from JSON", key)
			}
		}
		for _, name := range mapping.operations {
			op := operations[name]
			if op == nil {
				a.fail("missing operation %s", name)
				continue
			}
			request := a.resolve(op["requestBody"])
			media := "application/json"
			if mapping.formFields != nil {
				media = "multipart/form-data"
			}
			schema := a.resolve(object(object(request["content"])[media])["schema"])
			if request["required"] != true || schema == nil {
				a.fail("%s: missing required %s request", name, media)
				continue
			}
			if mapping.formFields == nil {
				if !a.fieldsMatch(schema, fields, mapping.module) {
					a.fail("%s: JSON schema differs from %s fields/types", name, key)
				}
				continue
			}
			properties := object(schema["properties"])
			if len(properties) != len(mapping.formFields) || schema["type"] != "object" {
				a.fail("%s: multipart fields differ from actual upload boundary", name)
			}
			for _, field := range mapping.formFields {
				property := object(properties[field])
				if property["type"] != "string" || (field == "file" || field == "bundle") && property["format"] != "binary" {
					a.fail("%s: invalid multipart field %s", name, field)
				}
			}
		}
	}
	if len(a.errors) != 0 {
		slices.Sort(a.errors)
		return fmt.Errorf("%s", strings.Join(a.errors, "\n"))
	}
	fmt.Printf("HTTP 请求契约通过：%d 项边界映射，%d 个操作的 WebSocket 票据位置。\n", len(mappings), len(operations))
	return nil
}

func main() {
	root := flag.String("root", "..", "repository root")
	flag.Parse()
	var routes []string
	if err := json.NewDecoder(os.Stdin).Decode(&routes); err != nil || len(routes) == 0 {
		fmt.Fprintln(os.Stderr, "missing WebSocket routes from route-matrix:", err)
		os.Exit(1)
	}
	a := audit{root: *root, webSocketRoutes: make(map[string]bool, len(routes)), types: map[string]*ast.StructType{}}
	for _, route := range routes {
		a.webSocketRoutes[route] = true
	}
	if err := a.run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
