package laravel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/VKCOM/php-parser/pkg/ast"
	"github.com/VKCOM/php-parser/pkg/conf"
	phperrors "github.com/VKCOM/php-parser/pkg/errors"
	"github.com/VKCOM/php-parser/pkg/parser"
	phpver "github.com/VKCOM/php-parser/pkg/version"
)

// configKeyRe restricts config keys to safe characters before embedding them in
// a php expression for the fallback resolver.
var configKeyRe = regexp.MustCompile(`^[A-Za-z0-9_.*-]+$`)

// phpParserVersion is the newest grammar php-parser implements. Syntax added
// after it (DNF types, typed class constants, property hooks, asymmetric
// visibility, the 8.5 pipe operator, …) is recovered from as a syntax error,
// which parsedFile.partial records so callers never present that AST as
// complete.
func phpParserVersion() *phpver.Version {
	return &phpver.Version{Major: phpParserMajor, Minor: phpParserMinor}
}

const (
	phpParserMajor = 8
	phpParserMinor = 1
)

// PHP literal spellings shared by constant fetches, env() casts and the
// artisan fallback's JSON output.
const (
	phpLitTrue  = "true"
	phpLitFalse = "false"
	phpLitNull  = "null"
)

// Laravel app directories the path helpers resolve to.
const (
	laravelAppDir     = "app"
	laravelConfigDir  = "config"
	laravelStorageDir = "storage"
	laravelDBDir      = "database"
)

// Config read failures. Each reads naturally once wrapped with its context.
var (
	errConfigUnexpectedRoot = errors.New("unexpected AST root")
	errConfigNoReturn       = errors.New("has no return statement")
	errConfigInvalidKey     = errors.New("invalid config key")
	errConfigNonJSON        = errors.New("returned non-JSON")
	// errConfigUnparsedReturn means the return statement itself was
	// unparseable; the read is lossy so the caller asks PHP instead.
	errConfigUnparsedReturn = errors.New("config return statement not parseable")
)

// configPreviewLen bounds how much of a bad artisan reply an error quotes.
const configPreviewLen = 200

// ConfigValue is a resolved config key.
type ConfigValue struct {
	// Value is the key's value; nil when not Found (or set to null).
	Value any
	// Found reports whether the key is set.
	Found bool
	// Lossy reports that static evaluation skipped dynamic constructs or
	// syntax newer than the parser, so Value may be incomplete and only
	// ConfigViaPHP gives the faithful answer.
	Lossy bool
}

// parsedFile is a PHP file's AST. partial reports that the parser hit syntax it
// does not understand and recovered by dropping the surrounding statement, so
// the tree may be missing parts of the file.
type parsedFile struct {
	root    *ast.Root
	partial bool
}

// evaluator evaluates config AST nodes against one project's root and
// environment. lossy records that a dynamic construct (array spread,
// unresolved call) was skipped, so the result is incomplete.
type evaluator struct {
	root  string
	env   map[string]string
	lossy bool
}

// newEvaluator returns an evaluator over the project's current environment.
// Only the project's own env files are consulted, never the process
// environment, so env() calls can't leak another root's variables.
func (p *Project) newEvaluator() *evaluator {
	return &evaluator{root: p.root, env: p.EnvMap(), lossy: false}
}

// parseFileAST parses any PHP file to its AST, cached by mtime/size (the lexing
// is the expensive part).
func (p *Project) parseFileAST(path string) (parsedFile, error) {
	return loadCached(p.cache, path, func(src []byte) (parsedFile, error) {
		var syntaxErrs int

		root, perr := parser.Parse(src, conf.Config{
			Version:          phpParserVersion(),
			ErrorHandlerFunc: func(*phperrors.Error) { syntaxErrs++ },
		})
		if perr != nil {
			return parsedFile{}, fmt.Errorf("parse %s: %w", filepath.Base(path), perr)
		}

		fileRoot, isRoot := root.(*ast.Root)
		if !isRoot {
			return parsedFile{}, fmt.Errorf("%w for %s", errConfigUnexpectedRoot, filepath.Base(path))
		}

		return parsedFile{root: fileRoot, partial: syntaxErrs > 0}, nil
	})
}

// readConfigFile evaluates config/<name>.php's returned value against the
// current env, and reports whether any dynamic construct or unparseable syntax
// was skipped.
func (p *Project) readConfigFile(name string) (any, bool, error) {
	file, err := p.parseFileAST(p.Path(laravelConfigDir, name+".php"))
	if err != nil {
		return nil, false, err
	}
	// Syntax newer than the parser's grammar leaves holes in the tree, so the
	// static result can't be trusted: route it through the PHP fallback.
	eval := p.newEvaluator()
	eval.lossy = file.partial

	for _, stmt := range file.root.Stmts {
		if ret, isReturn := stmt.(*ast.StmtReturn); isReturn {
			val := eval.evalPHP(ret.Expr)

			return val, eval.lossy, nil
		}
	}

	if file.partial {
		return nil, true, errConfigUnparsedReturn
	}

	return nil, false, fmt.Errorf("config/%s.php %w", name, errConfigNoReturn)
}

// ConfigViaPHP resolves a config key by booting the app via artisan and
// returning the merged value as JSON. It is the slow path for keys whose
// static read is Lossy.
func (p *Project) ConfigViaPHP(ctx context.Context, key string) (ConfigValue, error) {
	notFound := ConfigValue{Value: nil, Found: false, Lossy: false}

	if key == "" || !configKeyRe.MatchString(key) {
		return notFound, fmt.Errorf("%w %q", errConfigInvalidKey, key)
	}

	out, err := p.Artisan(ctx, "tinker", "--execute=echo json_encode(config('"+key+"'));")
	if err != nil {
		return notFound, err
	}

	out = strings.TrimSpace(out)
	if out == "" || out == phpLitNull {
		return notFound, nil
	}

	var val any

	err = json.Unmarshal([]byte(out), &val)
	if err != nil {
		return notFound, fmt.Errorf("php config(%q) %w: %s", key, errConfigNonJSON, preview(out))
	}

	return ConfigValue{Value: val, Found: true, Lossy: false}, nil
}

// preview cuts s to configPreviewLen bytes without leaving a split UTF-8
// sequence, marking the cut.
func preview(s string) string {
	if len(s) <= configPreviewLen {
		return s
	}

	return strings.ToValidUTF8(s[:configPreviewLen], "") + "…"
}

// Config statically resolves a dotted config key (file.path.into.array): the
// first segment is the config file, the rest navigate the returned structure.
func (p *Project) Config(key string) (ConfigValue, error) {
	segs := strings.Split(key, ".")

	val, lossy, err := p.readConfigFile(segs[0])
	if errors.Is(err, errConfigUnparsedReturn) {
		// No static value; the read is lossy, so callers ask PHP.
		val, err = nil, nil
	}

	if err != nil {
		return ConfigValue{Value: nil, Found: false, Lossy: lossy}, err
	}

	for _, seg := range segs[1:] {
		obj, isMap := val.(map[string]any)
		if !isMap {
			return ConfigValue{Value: nil, Found: false, Lossy: lossy}, nil
		}

		var present bool

		val, present = obj[seg]
		if !present {
			return ConfigValue{Value: nil, Found: false, Lossy: lossy}, nil
		}
	}

	return ConfigValue{Value: val, Found: true, Lossy: lossy}, nil
}

// ConfigString returns a config value as a string, falling back to def when it
// is unset, null, empty or unreadable.
func (p *Project) ConfigString(key, def string) string {
	cv, err := p.Config(key)
	if err != nil || !cv.Found || cv.Value == nil {
		return def
	}

	if s := fmt.Sprint(cv.Value); s != "" {
		return s
	}

	return def
}

// ConfigMap returns a config value that is an array with string keys, or nil.
func (p *Project) ConfigMap(key string) map[string]any {
	cv, err := p.Config(key)
	if err != nil || !cv.Found {
		return nil
	}

	obj, _ := cv.Value.(map[string]any)

	return obj
}

// ConfigFiles lists the app's config file names (without .php).
func (p *Project) ConfigFiles() ([]string, error) {
	entries, err := os.ReadDir(p.Path(laravelConfigDir))
	if err != nil {
		return nil, fmt.Errorf("list config files: %w", err)
	}

	var out []string

	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".php") {
			out = append(out, strings.TrimSuffix(entry.Name(), ".php"))
		}
	}

	return out, nil
}

// evalScalar evaluates literal scalar nodes, returning ok=false for non-scalars.
func evalScalar(node ast.Vertex) (any, bool) {
	switch scalar := node.(type) {
	case *ast.ScalarString:
		return unquotePHP(string(scalar.Value)), true
	case *ast.ScalarLnumber:
		num, _ := strconv.ParseInt(string(scalar.Value), 0, 64)

		return num, true
	case *ast.ScalarDnumber:
		num, _ := strconv.ParseFloat(string(scalar.Value), 64)

		return num, true
	case *ast.ScalarEncapsed:
		var buf strings.Builder

		for _, part := range scalar.Parts {
			if strPart, isStr := part.(*ast.ScalarEncapsedStringPart); isStr {
				buf.Write(strPart.Value)
			}
		}

		return buf.String(), true
	default:
		return nil, false
	}
}

// evalPHP evaluates a config AST node to a Go value.
func (e *evaluator) evalPHP(node ast.Vertex) any {
	if val, ok := evalScalar(node); ok {
		return val
	}

	switch expr := node.(type) {
	case *ast.ExprArray:
		return e.evalArray(expr)
	case *ast.ExprFunctionCall:
		return e.evalCall(nameString(expr.Function), expr.Args)
	case *ast.ExprStaticCall:
		return e.evalStaticCall(nameString(expr.Class), identString(expr.Call), expr.Args)
	default:
		return e.evalOperator(node)
	}
}

// evalOperator handles constant/operator/expression nodes. Anything it doesn't
// model marks the eval lossy, so callers ask PHP instead of trusting the nil.
func (e *evaluator) evalOperator(node ast.Vertex) any {
	if val, ok := evalConstant(node); ok {
		return val
	}

	if val, ok := e.evalConversion(node); ok {
		return val
	}

	if val, ok := e.evalControl(node); ok {
		return val
	}

	e.lossy = true

	return nil
}

// evalConstant resolves nil, bare constants and class constants.
func evalConstant(node ast.Vertex) (any, bool) {
	switch expr := node.(type) {
	case nil:
		return nil, true
	case *ast.ExprConstFetch:
		return constFetchValue(nameString(expr.Const)), true
	case *ast.ExprClassConstFetch:
		// Foo::class evaluates to the class name as written; other class
		// constants we can't resolve statically, so report them descriptively.
		if identString(expr.Const) == "class" {
			return nameString(expr.Class), true
		}

		return nameString(expr.Class) + "::" + identString(expr.Const), true
	default:
		return nil, false
	}
}

// constFetchValue maps true/false/null (any case) to Go values; other
// constants evaluate to their name.
func constFetchValue(name string) any {
	switch strings.ToLower(name) {
	case phpLitTrue:
		return true
	case phpLitFalse:
		return false
	case phpLitNull:
		return nil
	default:
		return name
	}
}

// evalConversion handles casts, unary minus and string concatenation.
func (e *evaluator) evalConversion(node ast.Vertex) (any, bool) {
	switch expr := node.(type) {
	case *ast.ExprUnaryMinus:
		return phpNegate(e.evalPHP(expr.Expr)), true
	case *ast.ExprBinaryConcat:
		return phpString(e.evalPHP(expr.Left)) + phpString(e.evalPHP(expr.Right)), true
	case *ast.ExprCastString:
		return phpString(e.evalPHP(expr.Expr)), true
	case *ast.ExprCastBool:
		return phpTruthy(e.evalPHP(expr.Expr)), true
	case *ast.ExprCastInt:
		return int64(phpFloat(e.evalPHP(expr.Expr))), true
	case *ast.ExprCastDouble:
		return phpFloat(e.evalPHP(expr.Expr)), true
	default:
		return nil, false
	}
}

// phpNegate negates a number; anything else evaluates to nil.
func phpNegate(val any) any {
	switch num := val.(type) {
	case int64:
		return -num
	case float64:
		return -num
	default:
		return nil
	}
}

// evalControl handles ??, parentheses, ternaries and boolean not.
func (e *evaluator) evalControl(node ast.Vertex) (any, bool) {
	switch expr := node.(type) {
	case *ast.ExprBinaryCoalesce:
		if left := e.evalPHP(expr.Left); left != nil {
			return left, true
		}

		return e.evalPHP(expr.Right), true
	case *ast.ExprBrackets:
		return e.evalPHP(expr.Expr), true
	case *ast.ExprTernary:
		return e.evalTernary(expr), true
	case *ast.ExprBooleanNot:
		return !phpTruthy(e.evalPHP(expr.Expr)), true
	default:
		return nil, false
	}
}

// evalTernary evaluates `a ? b : c` and the short `a ?: c` form.
func (e *evaluator) evalTernary(expr *ast.ExprTernary) any {
	cond := e.evalPHP(expr.Cond)
	if !phpTruthy(cond) {
		return e.evalPHP(expr.IfFalse)
	}

	if expr.IfTrue != nil {
		return e.evalPHP(expr.IfTrue)
	}

	return cond
}

// phpString converts a value the way PHP's string conversion does: null and
// false are "", true is "1", arrays are "Array".
func phpString(val any) string {
	switch typed := val.(type) {
	case nil:
		return ""
	case bool:
		if typed {
			return "1"
		}

		return ""
	case string:
		return typed
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case []any, map[string]any:
		return "Array"
	default:
		return fmt.Sprint(val)
	}
}

// phpTruthy reports PHP truthiness: null, false, 0, 0.0, "", "0" and empty
// arrays are false; everything else is true.
func phpTruthy(val any) bool {
	switch typed := val.(type) {
	case nil:
		return false
	case bool:
		return typed
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		return typed != "" && typed != "0"
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return true
	}
}

// phpFloat converts a scalar to a number the way PHP's numeric casts do for the
// values config files hold (leading-numeric strings, bools, null).
func phpFloat(val any) float64 {
	switch typed := val.(type) {
	case bool:
		if typed {
			return 1
		}

		return 0
	case int64:
		return float64(typed)
	case float64:
		return typed
	case string:
		num, _ := strconv.ParseFloat(leadingNumber.FindString(strings.TrimSpace(typed)), 64)

		return num
	default:
		return 0
	}
}

var leadingNumber = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?`)

// evalStaticCall handles the static helpers Laravel's stock config files call,
// such as Str::slug(env('APP_NAME', 'laravel'), '_') for cache and redis key
// prefixes. Any other call marks the eval lossy.
func (e *evaluator) evalStaticCall(class, method string, args []ast.Vertex) any {
	vals := e.evalArgs(args)

	if class == "Str" || class == "Illuminate\\Support\\Str" {
		arg := func(i int, def string) string {
			if i < len(vals) {
				return phpString(vals[i])
			}

			return def
		}

		switch method {
		case "slug":
			if slug, ok := strSlug(arg(0, ""), arg(1, "-")); ok {
				return slug
			}
		case "lower":
			return strings.ToLower(arg(0, ""))
		case "upper":
			return strings.ToUpper(arg(0, ""))
		default:
			// Other Str helpers fall through to the lossy placeholder.
		}
	}

	e.lossy = true

	return nil
}

// strSlug mirrors Laravel's Str::slug for ASCII input. It reports false for
// input it can't reproduce faithfully: non-ASCII text, which Laravel first
// transliterates, or an empty separator.
func strSlug(title, sep string) (string, bool) {
	if sep == "" {
		return "", false
	}

	for i := range len(title) {
		if title[i] >= utf8.RuneSelf {
			return "", false
		}
	}

	flip := "-"
	if sep == "-" {
		flip = "_"
	}

	qs := regexp.QuoteMeta(sep)
	title = regexp.MustCompile(`[`+regexp.QuoteMeta(flip)+`]+`).ReplaceAllLiteralString(title, sep)
	title = strings.ReplaceAll(title, "@", sep+"at"+sep)
	title = regexp.MustCompile(`[^`+qs+`\pL\pN\s]+`).ReplaceAllLiteralString(strings.ToLower(title), "")
	title = regexp.MustCompile(`[`+qs+`\s]+`).ReplaceAllLiteralString(title, sep)

	return strings.Trim(title, sep), true
}

// evalArray evaluates an array literal: a map when any item is keyed, else a
// list.
func (e *evaluator) evalArray(arr *ast.ExprArray) any {
	if arrayHasKey(arr) {
		return e.evalKeyedArray(arr)
	}

	out := []any{}

	for _, item := range arr.Items {
		if elem, isItem := item.(*ast.ExprArrayItem); isItem && elem.Val != nil && elem.EllipsisTkn == nil {
			out = append(out, e.evalPHP(elem.Val))
		}
	}

	return out
}

// arrayHasKey reports whether any non-spread item carries an explicit key.
func arrayHasKey(arr *ast.ExprArray) bool {
	for _, item := range arr.Items {
		if elem, isItem := item.(*ast.ExprArrayItem); isItem && elem.Key != nil && elem.EllipsisTkn == nil {
			return true
		}
	}

	return false
}

func (e *evaluator) evalKeyedArray(arr *ast.ExprArray) map[string]any {
	out := map[string]any{}
	idx := 0

	for _, item := range arr.Items {
		elem, isItem := item.(*ast.ExprArrayItem)
		// Skip spreads (`...$x`): they unpack a runtime value we can't
		// resolve statically. Mark the eval lossy so callers fall back to PHP.
		if isItem && elem.EllipsisTkn != nil {
			e.lossy = true

			continue
		}

		if !isItem || elem.Val == nil {
			continue
		}

		var key string
		if elem.Key != nil {
			key = phpString(e.evalPHP(elem.Key))
		} else {
			// Mixed array: unkeyed items take the next integer index.
			key = strconv.Itoa(idx)
			idx++
		}

		out[key] = e.evalPHP(elem.Val)
	}

	return out
}

// evalArgs evaluates a call's positional arguments.
func (e *evaluator) evalArgs(args []ast.Vertex) []any {
	vals := make([]any, 0, len(args))
	for _, node := range args {
		if arg, isArg := node.(*ast.Argument); isArg {
			vals = append(vals, e.evalPHP(arg.Expr))
		}
	}

	return vals
}

// evalCall handles the functions Laravel config files use.
func (e *evaluator) evalCall(name string, args []ast.Vertex) any {
	vals := e.evalArgs(args)

	if val, ok := e.evalBuiltin(name, vals); ok {
		return val
	}
	// Anything else, or a supported function called in a form not modeled
	// above.
	return e.unresolvedCall(name)
}

// evalBuiltin dispatches the modeled functions. ok=false means the function,
// or the form it was called in, isn't modeled.
func (e *evaluator) evalBuiltin(name string, vals []any) (any, bool) {
	if dir, isPathHelper := pathHelperDir(name); isPathHelper {
		return e.evalPathHelper(dir, vals), true
	}

	switch name {
	case "env":
		return e.evalEnvCall(vals), true
	case "explode":
		return evalExplode(vals)
	case "trim", "rtrim", "ltrim":
		return evalTrimCall(name, vals)
	case "array_filter":
		return evalArrayFilter(vals)
	case "parse_url":
		return evalParseURL(vals)
	default:
		return nil, false
	}
}

// evalTrimCall is trim/rtrim/ltrim($str[, $chars]).
func evalTrimCall(trimFn string, vals []any) (any, bool) {
	if len(vals) != 1 && len(vals) != phpArgPair {
		return nil, false
	}

	return phpTrim(trimFn, phpString(vals[0]), vals[1:]), true
}

// evalArrayFilter models only the callback-less form, which drops falsy
// values.
func evalArrayFilter(vals []any) (any, bool) {
	if len(vals) != 1 {
		return nil, false
	}

	return filterTruthy(vals[0]), true
}

// evalParseURL is parse_url($url, PHP_URL_*); the one-argument form returns
// an array we don't model.
func evalParseURL(vals []any) (any, bool) {
	if len(vals) != phpArgPair {
		return nil, false
	}

	return parseURLComponent(phpString(vals[0]), phpString(vals[1]))
}

// phpArgPair is the argument count of the two-argument call forms modeled.
const phpArgPair = 2

// evalEnvCall is env($key, $default): the .env value cast like Laravel does,
// else the default (or null).
func (e *evaluator) evalEnvCall(vals []any) any {
	if len(vals) == 0 {
		return nil
	}

	key := phpString(vals[0])
	if raw, found := e.env[key]; found {
		return castEnv(raw)
	}

	if len(vals) > 1 {
		return vals[1]
	}

	return nil
}

// pathHelperDir maps a Laravel path helper to its directory under the app
// root ("" for base_path).
func pathHelperDir(name string) (string, bool) {
	switch name {
	case "storage_path":
		return laravelStorageDir, true
	case "base_path":
		return "", true
	case "app_path":
		return laravelAppDir, true
	case "public_path":
		return "public", true
	case "resource_path":
		return "resources", true
	case "database_path":
		return laravelDBDir, true
	case "config_path":
		return laravelConfigDir, true
	default:
		return "", false
	}
}

// evalPathHelper is storage_path($sub) and friends: root/dir/sub.
func (e *evaluator) evalPathHelper(dir string, vals []any) string {
	parts := []string{e.root}
	if dir != "" {
		parts = append(parts, dir)
	}

	if len(vals) > 0 {
		parts = append(parts, phpString(vals[0]))
	}

	return filepath.Join(parts...)
}

// evalExplode is explode($sep, $str) with a non-empty separator.
func evalExplode(vals []any) (any, bool) {
	if len(vals) != phpArgPair || phpString(vals[0]) == "" {
		return nil, false
	}

	parts := strings.Split(phpString(vals[1]), phpString(vals[0]))

	out := make([]any, len(parts))
	for i, part := range parts {
		out[i] = part
	}

	return out, true
}

// unresolvedCall marks the eval lossy and returns a placeholder for a call we
// can't evaluate statically.
func (e *evaluator) unresolvedCall(name string) any {
	e.lossy = true

	return fmt.Sprintf("<%s(...)>", name)
}

// phpTrim implements trim/rtrim/ltrim with PHP's default character set or an
// explicit one (ranges like "a..z" aren't supported and are taken literally).
func phpTrim(trimFn, str string, chars []any) string {
	cut := " \t\n\r\x00\x0B"
	if len(chars) == 1 {
		cut = phpString(chars[0])
	}

	switch trimFn {
	case "rtrim":
		return strings.TrimRight(str, cut)
	case "ltrim":
		return strings.TrimLeft(str, cut)
	default:
		return strings.Trim(str, cut)
	}
}

// filterTruthy is array_filter without a callback: falsy values are dropped.
// Lists stay lists (PHP would keep the original integer keys).
func filterTruthy(val any) any {
	switch typed := val.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, elem := range typed {
			if phpTruthy(elem) {
				out[k] = elem
			}
		}

		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, val := range typed {
			if phpTruthy(val) {
				out = append(out, val)
			}
		}

		return out
	default:
		return nil
	}
}

// parseURLComponent is parse_url($url, PHP_URL_*) for the components config
// files ask for. A missing component is null, as in PHP.
func parseURLComponent(raw, component string) (any, bool) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, true // PHP returns false; null reads the same to a config
	}

	if component == "PHP_URL_PORT" {
		port, perr := strconv.ParseInt(parsed.Port(), 10, 64)
		if perr != nil {
			return nil, true
		}

		return port, true
	}

	val, known := urlStringComponent(parsed, component)
	if !known {
		return nil, false
	}

	if val == "" {
		return nil, true
	}

	return val, true
}

// urlStringComponent returns the string-valued PHP_URL_* components.
func urlStringComponent(parsed *url.URL, component string) (string, bool) {
	switch component {
	case "PHP_URL_SCHEME":
		return parsed.Scheme, true
	case "PHP_URL_HOST":
		return parsed.Hostname(), true
	case "PHP_URL_USER":
		return parsed.User.Username(), true
	case "PHP_URL_PATH":
		return parsed.Path, true
	case "PHP_URL_QUERY":
		return parsed.RawQuery, true
	case "PHP_URL_FRAGMENT":
		return parsed.Fragment, true
	default:
		return "", false
	}
}

// castEnv mirrors Laravel's env() coercion of common string values.
func castEnv(raw string) any {
	switch strings.ToLower(raw) {
	case phpLitTrue, "(true)":
		return true
	case phpLitFalse, "(false)":
		return false
	case phpLitNull, "(null)":
		return nil
	case "empty", "(empty)":
		return ""
	default:
		// Anything else is a literal string, quotes aside.
	}
	// Strip surrounding quotes Laravel allows in .env values.
	if len(raw) >= phpQuotedMinLen && raw[0] == '"' && raw[len(raw)-1] == '"' {
		return raw[1 : len(raw)-1]
	}

	return raw
}

// phpQuotedMinLen is the shortest quoted string: just the two quotes.
const phpQuotedMinLen = 2

// identString returns the value of an *ast.Identifier node.
func identString(node ast.Vertex) string {
	if id, ok := node.(*ast.Identifier); ok {
		return string(id.Value)
	}

	return ""
}

// nameString extracts a dotted/plain name from a Name/NamePart node.
func nameString(node ast.Vertex) string {
	switch name := node.(type) {
	case *ast.Name:
		var parts []string

		for _, part := range name.Parts {
			if namePart, isPart := part.(*ast.NamePart); isPart {
				parts = append(parts, string(namePart.Value))
			}
		}

		return strings.Join(parts, "\\")
	case *ast.NamePart:
		return string(name.Value)
	default:
		return ""
	}
}

// unquotePHP strips quotes from a PHP string literal token and unescapes the
// minimal set of escapes that appear in config files.
func unquotePHP(lit string) string {
	if len(lit) < phpQuotedMinLen {
		return lit
	}

	quote := lit[0]
	if (quote != '\'' && quote != '"') || lit[len(lit)-1] != quote {
		return lit
	}

	inner := lit[1 : len(lit)-1]
	if quote == '\'' {
		inner = strings.ReplaceAll(inner, `\'`, `'`)
		inner = strings.ReplaceAll(inner, `\\`, `\`)

		return inner
	}

	unescape := strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, "\n", `\t`, "\t", `\r`, "\r")

	return unescape.Replace(inner)
}
