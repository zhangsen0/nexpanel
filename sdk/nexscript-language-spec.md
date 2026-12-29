# NexScript Language Specification (v1 draft)

NexScript is the development-time source language for NexPanel plugins. The
SDK compiler (`sdk/nexscript`, exposed as `tools/nxc` and
`nexpanel plugin build`) compiles it to the frozen NVM bytecode format in
`internal/plugin/nvm`. Target hosts never install the compiler: only the core
binary and `.nxp` plugin packages are deployed.

NexScript is deliberately small. It is not a general-purpose programming
language: there are no closures, structs, `for` loops, exceptions,
async/await, pointers, FFI, dynamic `eval`, threads or direct system calls.
All host access goes through `panel.*` calls and the core permission model.

## Compilation pipeline

```text
source/*.nxs -> lexer -> parser -> AST -> static checks -> NVM Module
            -> nvm.Validate -> nvm.Encode -> module.nvm
```

* `nvm.Module` is the single in-memory representation; the NVM package owns
  encoding, decoding, verification and execution.
* Compilation is deterministic: the same sources produce the same constants,
  functions and bytecode.
* Every emitted instruction records a source-map entry `(function, pc, file,
  line)`. The file name is project-relative (for example `source/main.nxs`).
* Errors are reported as `file:line:col: message`.

## Lexical structure

* Whitespace is ignored. Line comments start with `//`; block comments are
  `/* ... */`.
* Identifiers start with a Unicode letter or `_` and continue with letters,
  digits or `_`.
* Integer literals are decimal or hexadecimal (`0x2a`), 64-bit signed.
* String literals use double or single quotes and support `\n`, `\t`, `\r`,
  `\\`, `\"`, `\'`, `\0`, `\xHH`, `\uHHHH` and `\UHHHHHHHH`.
* Keywords: `import`, `export`, `fn`, `let`, `return`, `if`, `else`, `while`,
  `break`, `continue`, `true`, `false`, `null`. Keywords are not identifiers.
* Operators: `+ - * / % == != < <= > >= && || ! =`, delimiters
  `( ) { } [ ] , ; : .`, and `->`.

## Grammar

```text
program      = { import | function } ;
import       = "import" ( dotted-ident | string ) [ ";" ] ;
function     = [ "export" ] "fn" ident "(" [ params ] ")" [ "->" type ] block ;
params       = param { "," param } [ "," ] ;
param        = ident [ ":" type ] ;
type         = ident { "." ident } { "[]" } ;

block        = "{" { statement } "}" ;
statement    = "let" ident [ ":" type ] "=" expr ";"     // create a scoped local
             | target "=" expr ";"                       // target = ident | index | field
             | "return" [ expr ] ";" ;
             | "if" "(" expr ")" block [ "else" ( if-statement | block ) ]
             | "while" "(" expr ")" block
             | "break" ";" | "continue" ";" | ";"         // empty statement
             | expr ";" ;                                // expression statement (normally a call)

expr         = or ;
or           = and { "||" and } ;
and          = equality { "&&" equality } ;
equality     = comparison { ( "==" | "!=" ) comparison } ;
comparison   = additive { ( "<" | "<=" | ">" | ">=" ) additive } ;
additive     = multiplicative { ( "+" | "-" ) multiplicative } ;
multiplicative = unary { ( "*" | "/" | "%" ) unary } ;
unary        = ( "!" | "-" | "+" ) unary | postfix ;
postfix      = primary { "(" [ args ] ")" | "[" expr "]" | "." ident } ;
args         = expr { "," expr } [ "," ] ;
primary      = int | string | "true" | "false" | "null" | ident
             | "(" expr ")"
             | "[" [ expr { "," expr } [ "," ] ] "]"
             | "{" [ map-entry { "," map-entry } [ "," ] ] "}" ;
map-entry    = ( string | ident ) ":" expr ;
```

### Imports

`import` may appear at top level and must name a host namespace under
`panel.*` (for example `import panel.core` or `import panel.storage.put`).
Imports are declarations only: they contribute no runtime code and carry no
privileges. Any `panel.*` host call still requires a capability declaration in
`plugin.json` and administrator approval. Imports outside the `panel.*`
namespace are rejected by the compiler.

### Functions and entrypoints

* `export fn` is exported in the NVM module and may be referenced by
  `plugin.json` entrypoints. Non-exported functions are internal.
* Function names must be unique across all `source/*.nxs` files. Function
  calls may refer to functions declared later or in another file.
* Parameter names must be unique within a function. Types are checked only for
  basic duplicate/known-name purposes; values are dynamically typed in NVM.
* A function that reaches the end implicitly returns `null`. Every compiled
  function ends with `RET`.
* Calling convention used by the core dispatcher and the dev host:
  * `argc == 0`: no arguments (for example dashboard's `get_dashboard()`).
  * `argc == 1`: the request `args` map is passed as the single argument.
  * `argc == 2`: used by an `api` dispatcher — `(method string, args map)`.
* The host context (plugin id, user, request id, permissions) is injected by
  the core runtime and is never passed by the plugin. Plugin code cannot forge
  it.

### Locals and assignment

* `let x = expr;` creates a new local in the current block scope. Shadowing an
  outer scope is allowed; declaring the same name twice in one scope is an
  error. A `let` initializer is evaluated before the name becomes visible.
* `x = expr;` updates a visible local.
* `container[index] = value;` and `container.field = value;` update a list or
  map held in a local variable. The base must be a local variable.
* Undefined locals, functions, duplicate parameters/functions and
  `break`/`continue` outside a loop are compile errors.

### Expressions and operators

* Integer arithmetic: `+ - * / %`, unary `-`. Division/modulo by zero raises a
  runtime VM error.
* `+` is integer addition when both operands are statically known integers and
  string concatenation when either operand is statically known to be a
  string. Unknown/dynamic operands compile to `ADD`, which accepts int+int or
  string+string at runtime. List/map concatenation does not exist and is a
  compile error when known statically.
* Comparisons: `== != < <= > >=`; equality is structural for lists/maps.
* Logical `&&` and `||` short-circuit. They compile to conditional jumps and
  evaluate to a boolean (`false`/`true` respectively) only when the short
  circuit is taken; otherwise the value of the right operand is produced.
* `!` converts truthiness to boolean; `-` negates an integer.
* List literals construct a fixed-length list with `LIST_NEW`. A list's length
  cannot change: there is no append/push opcode in NVM v1. Use index assignment
  to update elements and allocate a fixed number of elements with `null` as
  placeholders when you need a small table.
* Map literals construct a map with `MAP_NEW`; keys must be string literals or
  identifiers (treated as string keys). Duplicate keys are allowed and the
  last value wins at runtime.
* `a[b]` indexes a list with an integer or a map with a string; a missing map
  key yields `null`. `a.b` is sugar for `a["b"]`.
* Strings are Unicode scalar sequences for indexing and `len`; string `+`
  concatenates. `len(x)` supports strings, bytes, lists and maps.

### Calls

* Callee paths beginning with `panel.` compile to `CALL_HOST` with the dotted
  name. The known host calls and their fixed arities are:

  | host call | arity |
  |---|---|
  | `panel.core.invoke(capability, operation, args)` | 3 |
  | `panel.storage.get(namespace, key)` | 2 |
  | `panel.storage.put(namespace, key, value)` | 3 |
  | `panel.storage.delete(namespace, key)` | 2 |
  | `panel.jobs.enqueue(handler, args, schedule)` | 3 |
  | `panel.events.publish(topic, payload)` | 2 |
  | `panel.logs.write(level, message, fields)` | 3 |
  | `panel.http.request(profile, request)` | 2 |

  Unknown `panel.*` calls are accepted by the compiler so the SDK can evolve
  ahead of the schema, but `nexpanel plugin build/test/validate` reject host
  call names that are absent from `sdk/host-api.schema.json`. For
  `panel.core.invoke`, the SDK quality gate requires literal string
  capability/operation arguments so the used capability can be checked against
  `plugin.json`.
* Other calls must name a function declared in the project. Calls to
  non-exported functions compile to `CALL` with the function index. Arity must
  match exactly. `len(x)` is a compiler builtin that emits `LEN`.
* Call targets with dots that are not `panel.*` (for example `obj.method()`)
  are not supported; use an explicit function call on extracted values.

## Types

Type annotations are optional and advisory. The compiler uses them, together
with simple literal inference, to choose `ADD` versus `CONCAT`. Recognized
primitive spellings are `int`, `string`, `bool`, `list`/`array`,
`map`/`object`; any other name (for example `Result`, `RequestContext`) is
treated as dynamic/unknown. No struct types or generics exist. Runtime host
API validation is authoritative for argument shapes.

## Source maps and errors

* Every instruction emitted for a function has a source-map entry. The file is
  the project-relative `.nxs` path and the line is the statement/expression
  line that produced the instruction.
* Lexer, parser and static-check errors include file, line and column.
* `nexscript.FormatError(err)` renders an error as a single line.
* Runtime VM errors report the function/PC; consumers can map the PC back to
  source using the module source map.

## Public Go API

```go
func Compile(src []byte, filename string) (*nvm.Module, error)
func CompileFile(path string) (*nvm.Module, error)
func CompileSources(sources []Source) (*Result, error) // multi-file; exposes HostCalls/Capabilities

type Source struct { Name string; Content []byte }
type Result struct {
    Module       *nvm.Module
    HostCalls    []HostCall
    Capabilities []string
    Functions    []string
}
func FormatError(err error) string
```

Encoding and verification are owned by the NVM package:

```go
raw, err := nvm.Encode(mod)
mod, err = nvm.Decode(raw)
err = nvm.Validate(mod)
```

## Example

```text
import panel.core

// One args map for entrypoints that accept arguments.
export fn get_dashboard() -> Result {
    let info = panel.core.invoke("system.info.read", "identity", {});
    let metrics = panel.core.invoke("system.metrics.read", "metrics", {});
    let tasks = panel.core.invoke("tasks.read", "list", {"limit": 5});
    return {"identity": info, "metrics": metrics, "tasks": tasks};
}

// A helper that reads a list returned by a capability. NVM v1 lists have a
// fixed length; update elements by index instead of appending.
export fn first_task_name(args: map) -> string {
    let tasks = panel.core.invoke("tasks.read", "list", {"limit": 5});
    if (len(tasks) == 0) {
        return "";
    }
    let task = tasks[0];
    return task.name;
}
```

`panel.core.invoke` capability strings must be literals so the SDK can verify
that each used capability is declared in `plugin.json`.

## Limits

Compilation enforces NVM structural limits (constants, locals, function count,
code size) and the NVM verifier enforces instruction encoding, jump targets,
stack depth and call/return structure. Runtime limits (fuel, memory, timeout,
output size) are applied by the core VM, not by the compiler.
