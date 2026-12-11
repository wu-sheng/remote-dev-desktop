package codeview

import (
	"path"
	"strings"
)

// The file types the view colors, by id: each has a lexer and a display name.

var (
	dq      = quote{open: `"`, close: `"`, escape: true}
	sq      = quote{open: `'`, close: `'`, escape: true}
	charQ   = quote{open: `'`, close: `'`, escape: true, char: true}
	backQ   = quote{open: "`", close: "`", multiline: true}
	tmplQ   = quote{open: "`", close: "`", escape: true, multiline: true}
	tripleD = quote{open: `"""`, close: `"""`, escape: true, multiline: true}
	tripleS = quote{open: `'''`, close: `'''`, escape: true, multiline: true}
	rawS    = quote{open: `'`, close: `'`, multiline: true}
	mlD     = quote{open: `"`, close: `"`, escape: true, multiline: true}

	cComments = [][2]string{{"/*", "*/"}}
)

var cKeywords = "auto break case const continue default do else enum extern for goto if inline register restrict return " +
	"sizeof static struct switch typedef union volatile while _Bool _Atomic _Static_assert _Noreturn _Thread_local"
var cTypes = "char double float int long short signed unsigned void size_t ssize_t ptrdiff_t intptr_t uintptr_t int8_t " +
	"int16_t int32_t int64_t uint8_t uint16_t uint32_t uint64_t bool FILE"

var jsKeywords = "async await break case catch class const continue debugger default delete do else export extends " +
	"finally for from function get if import in instanceof let new of return set static super switch this throw try " +
	"typeof var void while with yield"
var jsConsts = "true false null undefined NaN Infinity"
var jsTypes = "Array Object String Number Boolean Promise Map Set WeakMap WeakSet Symbol Error JSON Math Date RegExp BigInt"

var javaKeywords = "abstract assert break case catch class const continue default do else enum extends final finally " +
	"for goto if implements import instanceof interface native new package private protected public return static " +
	"strictfp super switch synchronized this throw throws transient try volatile while var record sealed permits yield"

var defs = map[string]*langDef{
	"go": {line: []string{"//"}, block: cComments, quotes: []quote{dq, backQ, charQ}, calls: true,
		keywords: wordSet("break case chan const continue default defer else fallthrough for func go goto if import " +
			"interface map package range return select struct switch type var"),
		types: wordSet("bool byte complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string " +
			"uint uint8 uint16 uint32 uint64 uintptr any comparable"),
		consts: wordSet("true false nil iota")},
	"gomod": {line: []string{"//"}, quotes: []quote{dq, backQ},
		keywords: wordSet("module go require replace exclude retract toolchain godebug tool ignore")},
	"js": {line: []string{"//"}, block: cComments, quotes: []quote{dq, sq, tmplQ}, identExtra: "$", calls: true, at: true,
		keywords: wordSet(jsKeywords), types: wordSet(jsTypes), consts: wordSet(jsConsts)},
	"ts": {line: []string{"//"}, block: cComments, quotes: []quote{dq, sq, tmplQ}, identExtra: "$", calls: true, at: true,
		keywords: wordSet(jsKeywords + " abstract as asserts declare enum implements interface keyof namespace private " +
			"protected public readonly type unique satisfies override infer is module"),
		types:  wordSet(jsTypes + " any unknown never void string number boolean object bigint symbol Record Partial Readonly"),
		consts: wordSet(jsConsts)},
	"python": {line: []string{"#"}, quotes: []quote{tripleD, tripleS, dq, sq}, strPrefix: "rbfu", at: true, calls: true,
		keywords: wordSet("and as assert async await break class continue def del elif else except finally for from " +
			"global if import in is lambda nonlocal not or pass raise return try while with yield match case"),
		types: wordSet("int float str bytes bool list dict set tuple object type complex frozenset bytearray " +
			"Exception ValueError TypeError KeyError RuntimeError"),
		consts: wordSet("True False None self cls")},
	"rust": {line: []string{"//"}, block: cComments, quotes: []quote{mlD, charQ}, strPrefix: "br", calls: true,
		keywords: wordSet("as async await break const continue crate dyn else enum extern fn for if impl in let loop " +
			"match mod move mut pub ref return self Self static struct super trait type unsafe use where while macro_rules"),
		types: wordSet("bool char i8 i16 i32 i64 i128 isize u8 u16 u32 u64 u128 usize f32 f64 str String Vec Option " +
			"Result Box Rc Arc HashMap"),
		consts: wordSet("true false None Some Ok Err")},
	"java": {line: []string{"//"}, block: cComments, quotes: []quote{tripleD, dq, charQ}, at: true, calls: true,
		keywords: wordSet(javaKeywords),
		types:    wordSet("boolean byte char double float int long short void String Object Integer Long Boolean List Map Set"),
		consts:   wordSet("true false null")},
	"kotlin": {line: []string{"//"}, block: cComments, quotes: []quote{tripleD, dq, charQ}, at: true, calls: true,
		keywords: wordSet("as break class continue do else for fun if in interface is object package return super " +
			"this throw try typealias typeof val var when while by catch constructor finally get import init set where " +
			"abstract annotation companion const data enum external final infix inline inner internal lateinit open " +
			"operator out override private protected public reified sealed suspend tailrec vararg"),
		types:  wordSet("Int Long Short Byte Double Float Boolean Char String Unit Any Nothing List Map Set Array"),
		consts: wordSet("true false null")},
	"c": {line: []string{"//"}, block: cComments, quotes: []quote{dq, charQ}, preproc: true, calls: true,
		keywords: wordSet(cKeywords), types: wordSet(cTypes), consts: wordSet("NULL true false")},
	"cpp": {line: []string{"//"}, block: cComments, quotes: []quote{dq, charQ}, preproc: true, calls: true,
		keywords: wordSet(cKeywords + " alignas alignof and asm catch class constexpr consteval constinit const_cast " +
			"decltype delete dynamic_cast explicit export friend mutable namespace new noexcept not operator or private " +
			"protected public reinterpret_cast requires static_assert static_cast template this thread_local throw try " +
			"typeid typename using virtual co_await co_return co_yield concept override final"),
		types:  wordSet(cTypes + " std string vector map wchar_t char8_t char16_t char32_t"),
		consts: wordSet("nullptr true false NULL")},
	"csharp": {line: []string{"//"}, block: cComments, quotes: []quote{dq, charQ}, preproc: true, calls: true,
		keywords: wordSet("abstract as base break case catch checked class const continue default delegate do else " +
			"enum event explicit extern finally fixed for foreach goto if implicit in interface internal is lock " +
			"namespace new operator out override params private protected public readonly ref return sealed sizeof " +
			"stackalloc static struct switch this throw try typeof unchecked unsafe using virtual volatile while async " +
			"await var get set init record yield when where"),
		types:  wordSet("bool byte char decimal double float int long object sbyte short string uint ulong ushort void dynamic"),
		consts: wordSet("true false null")},
	"swift": {line: []string{"//"}, block: cComments, quotes: []quote{tripleD, dq}, at: true, calls: true,
		keywords: wordSet("associatedtype class deinit enum extension fileprivate func import init inout internal let " +
			"open operator private protocol public rethrows static struct subscript typealias var break case continue " +
			"default defer do else fallthrough for guard if in repeat return switch where while as catch is super self " +
			"Self throw throws try async await actor some any"),
		types:  wordSet("Int Double Float Bool String Character Array Dictionary Set Optional Void"),
		consts: wordSet("true false nil")},
	"ruby": {line: []string{"#"}, quotes: []quote{dq, sq}, at: true, identExtra: "?!",
		keywords: wordSet("alias and begin break case class def defined? do else elsif end ensure for if in module next " +
			"not or redo rescue retry return self super then undef unless until when while yield require " +
			"require_relative attr_accessor attr_reader attr_writer private protected public"),
		consts: wordSet("true false nil")},
	"php": {line: []string{"//", "#"}, block: cComments, quotes: []quote{dq, sq}, vars: true, calls: true,
		keywords: wordSet("abstract and array as break callable case catch class clone const continue declare default " +
			"do echo else elseif empty extends final finally fn for foreach function global goto if implements include " +
			"include_once instanceof insteadof interface isset list match namespace new or print private protected " +
			"public readonly require require_once return static switch throw trait try unset use var while xor yield"),
		consts: wordSet("true false null TRUE FALSE NULL")},
	"shell": {line: []string{"#"}, hashWord: true, quotes: []quote{mlD, rawS}, vars: true,
		keywords: wordSet("if then else elif fi case esac for select while until do done in function return local " +
			"export readonly declare typeset unset shift break continue exit eval exec source trap set"),
		consts: wordSet("true false")},
	"sql": {line: []string{"--"}, block: cComments, quotes: []quote{{open: "'", close: "'", multiline: true}, {open: `"`, close: `"`}, {open: "`", close: "`"}},
		fold: true, calls: true,
		keywords: wordSet("select from where and or not insert into values update set delete create table drop alter " +
			"add column index primary key foreign references join inner left right outer full cross on as group by " +
			"order having limit offset union all distinct case when then else end is null like ilike in between exists " +
			"view trigger procedure function returns return begin commit rollback transaction if with recursive default " +
			"unique check constraint cascade asc desc grant revoke database schema replace temporary temp explain"),
		types: wordSet("int integer bigint smallint tinyint serial bigserial decimal numeric real double float boolean " +
			"bool char varchar text date time timestamp timestamptz interval uuid json jsonb blob bytea"),
		consts: wordSet("true false")},
	"lua": {line: []string{"--"}, block: [][2]string{{"--[[", "]]"}}, quotes: []quote{{open: "[[", close: "]]", multiline: true}, dq, sq}, calls: true,
		keywords: wordSet("and break do else elseif end for function goto if in local not or repeat return then until while"),
		consts:   wordSet("true false nil")},
	"scala": {line: []string{"//"}, block: cComments, quotes: []quote{tripleD, dq, charQ}, at: true, calls: true,
		keywords: wordSet("abstract case catch class def do else extends final finally for forSome if implicit import " +
			"lazy match new object override package private protected return sealed super this throw trait try type val " +
			"var while with yield given using enum then export"),
		types:  wordSet("Int Long Double Float Boolean String Unit Any Nothing Option List Map Seq"),
		consts: wordSet("true false null")},
	"dart": {line: []string{"//"}, block: cComments, quotes: []quote{tripleD, tripleS, dq, sq}, at: true, calls: true,
		keywords: wordSet("abstract as assert async await break case catch class const continue covariant default " +
			"deferred do dynamic else enum export extends extension external factory final finally for get hide if " +
			"implements import in interface is late library mixin new on operator part required rethrow return set show " +
			"static super switch sync this throw try typedef var void while with yield"),
		types:  wordSet("int double num String bool List Map Set Future Stream Object"),
		consts: wordSet("true false null")},
	"proto": {line: []string{"//"}, block: cComments, quotes: []quote{dq, sq},
		keywords: wordSet("syntax edition package import option message enum service rpc returns stream repeated " +
			"optional required oneof map reserved extensions extend to max"),
		types: wordSet("double float int32 int64 uint32 uint64 sint32 sint64 fixed32 fixed64 sfixed32 sfixed64 bool " +
			"string bytes"),
		consts: wordSet("true false")},
	"groovy": {line: []string{"//"}, block: cComments, quotes: []quote{tripleD, tripleS, dq, sq}, at: true, calls: true, vars: true,
		keywords: wordSet(javaKeywords + " def as in trait"),
		consts:   wordSet("true false null")},
	"hcl": {line: []string{"#", "//"}, block: cComments, quotes: []quote{dq}, keyEquals: true, identExtra: "-",
		keywords: wordSet("resource data variable output locals module provider terraform for in if dynamic"),
		consts:   wordSet("true false null")},
	"make": {line: []string{"#"}, quotes: []quote{dq, sq}, vars: true, targets: true, identExtra: "-./%",
		keywords: wordSet("include -include sinclude ifeq ifneq ifdef ifndef else endif define endef export unexport override vpath")},
	"docker": {lineStart: []string{"#"}, quotes: []quote{dq, sq}, vars: true, fold: true, firstWord: true,
		keywords: wordSet("from run cmd label maintainer expose env add copy entrypoint volume user workdir arg onbuild " +
			"stopsignal healthcheck shell")},
	"json": {line: []string{"//"}, block: cComments, quotes: []quote{dq}, keyColon: true,
		consts: wordSet("true false null")},
	"toml": {line: []string{"#"}, quotes: []quote{tripleD, tripleS, dq, {open: "'", close: "'"}}, keyEquals: true,
		sections: true, identExtra: "-.", consts: wordSet("true false inf nan")},
	"ini": {lineStart: []string{"#", ";"}, quotes: []quote{dq}, keyEquals: true, sections: true, identExtra: "-.",
		consts: wordSet("true false yes no on off")},
	"conf":       {line: []string{"#"}, hashWord: true, quotes: []quote{dq, sq}},
	"properties": {lineStart: []string{"#", "!"}, keyEquals: true, identExtra: "-."},
	"env": {lineStart: []string{"#"}, quotes: []quote{dq, rawS}, keyEquals: true, vars: true,
		keywords: wordSet("export")},
	"ignore": {lineStart: []string{"#"}},
}

// lexers maps each file type id to its lexer.
var lexers = func() map[string]func(string, *spans) {
	m := map[string]func(string, *spans){
		"markup":   lexMarkup,
		"markdown": lexMarkdown,
		"diff":     lexDiff,
		"css":      lexCSS(false),
		"scss":     lexCSS(true),
		"yaml":     lexYAML,
	}
	for id, d := range defs {
		m[id] = d.lex
	}
	return m
}()

var langNames = map[string]string{
	"go": "Go", "gomod": "Go module", "js": "JavaScript", "ts": "TypeScript", "python": "Python", "rust": "Rust",
	"java": "Java", "kotlin": "Kotlin", "c": "C", "cpp": "C++", "csharp": "C#", "swift": "Swift", "ruby": "Ruby",
	"php": "PHP", "shell": "Shell", "sql": "SQL", "lua": "Lua", "scala": "Scala", "dart": "Dart",
	"proto": "Protocol Buffers", "groovy": "Groovy", "hcl": "HCL", "make": "Makefile", "docker": "Dockerfile",
	"json": "JSON", "toml": "TOML", "ini": "INI", "conf": "Config", "properties": "Properties", "env": "Env",
	"ignore": "Ignore list", "markup": "Markup", "markdown": "Markdown", "diff": "Diff", "css": "CSS",
	"scss": "SCSS", "yaml": "YAML",
}

var byName = map[string]string{
	"makefile": "make", "gnumakefile": "make", "dockerfile": "docker", "containerfile": "docker",
	"go.mod": "gomod", "go.work": "gomod", "jenkinsfile": "groovy", "vagrantfile": "ruby", "gemfile": "ruby",
	"rakefile": "ruby", ".gitignore": "ignore", ".dockerignore": "ignore", ".gitattributes": "ignore",
	".bashrc": "shell", ".bash_profile": "shell", ".profile": "shell", ".zshrc": "shell", ".env": "env",
	".editorconfig": "ini", ".npmrc": "ini", ".gitmodules": "ini", ".gitconfig": "ini", "pipfile": "toml",
	"cargo.lock": "toml", "poetry.lock": "toml",
}

var byExt = map[string]string{
	".go": "go", ".js": "js", ".mjs": "js", ".cjs": "js", ".jsx": "js", ".ts": "ts", ".tsx": "ts", ".mts": "ts",
	".cts": "ts", ".py": "python", ".pyi": "python", ".pyw": "python", ".rs": "rust", ".java": "java",
	".kt": "kotlin", ".kts": "kotlin", ".c": "c", ".h": "c", ".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp",
	".hpp": "cpp", ".hh": "cpp", ".hxx": "cpp", ".cs": "csharp", ".swift": "swift", ".rb": "ruby", ".rake": "ruby",
	".gemspec": "ruby", ".php": "php", ".sh": "shell", ".bash": "shell", ".zsh": "shell", ".ksh": "shell",
	".sql": "sql", ".lua": "lua", ".scala": "scala", ".sc": "scala", ".dart": "dart", ".proto": "proto",
	".groovy": "groovy", ".gradle": "groovy", ".tf": "hcl", ".hcl": "hcl", ".tfvars": "hcl", ".json": "json",
	".jsonc": "json", ".json5": "json", ".jsonl": "json", ".ndjson": "json", ".webmanifest": "json",
	".yaml": "yaml", ".yml": "yaml", ".toml": "toml", ".ini": "ini", ".cfg": "conf", ".conf": "conf",
	".cnf": "ini", ".service": "ini", ".timer": "ini", ".socket": "ini", ".desktop": "ini",
	".properties": "properties", ".env": "env", ".html": "markup", ".htm": "markup", ".xhtml": "markup",
	".xml": "markup", ".svg": "markup", ".vue": "markup", ".svelte": "markup", ".xsd": "markup", ".xsl": "markup",
	".plist": "markup", ".md": "markdown", ".markdown": "markdown", ".mdx": "markdown", ".css": "css",
	".scss": "scss", ".less": "scss", ".diff": "diff", ".patch": "diff", ".mk": "make", ".dockerfile": "docker",
}

// detectLang picks a file type id from the file's name, or its "#!" line: "" for plain text.
func detectLang(name, text string) string {
	base := strings.ToLower(name)
	if id, ok := byName[base]; ok {
		return id
	}
	switch {
	case strings.HasPrefix(base, "dockerfile.") || strings.HasPrefix(base, "containerfile."):
		return "docker"
	case strings.HasPrefix(base, "makefile."):
		return "make"
	case strings.HasPrefix(base, ".env."):
		return "env"
	}
	if id, ok := byExt[path.Ext(base)]; ok {
		return id
	}
	if line, ok := strings.CutPrefix(text, "#!"); ok {
		line, _, _ = strings.Cut(line, "\n")
		f := strings.Fields(line)
		if len(f) == 0 {
			return ""
		}
		prog := path.Base(f[0])
		if prog == "env" && len(f) > 1 {
			prog = f[len(f)-1]
			for _, a := range f[1:] {
				if !strings.HasPrefix(a, "-") && !strings.Contains(a, "=") {
					prog = path.Base(a)
					break
				}
			}
		}
		switch {
		case strings.HasPrefix(prog, "python"):
			return "python"
		case prog == "sh" || prog == "bash" || prog == "zsh" || prog == "ksh" || prog == "dash":
			return "shell"
		case prog == "node" || prog == "deno" || prog == "bun":
			return "js"
		case prog == "ruby":
			return "ruby"
		case prog == "php":
			return "php"
		case strings.HasPrefix(prog, "lua"):
			return "lua"
		}
	}
	return ""
}
