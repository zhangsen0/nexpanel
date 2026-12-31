# NVM — NexPanel Virtual Machine

This package implements the frozen NVM1 format, verifier, assembler and
interpreter described in `docs/interfaces.md` (sections 2 and 3) and
`docs/architecture.md` (4.6, 4.7, 17.2). The types, opcodes and limits in
`format.go` are the ABI; this package adds behavior around them.

The VM is a deterministic stack machine. It has no pointers, FFI, sockets,
files, processes, environment access, reflection hooks or native code loading.
The non-test files import only pure standard-library packages plus
`internal/errs`; `TestNoForbiddenImports` enforces that whitelist.

## Exported API

```go
// Format and verification
func Encode(m *Module) ([]byte, error)
func Decode(data []byte) (*Module, error)   // parses and runs Validate
func Validate(m *Module) *errs.Error        // PLUGIN_INVALID on failure

// Runtime
func New(mod *Module, limits Limits, host HostCall) (*VM, error)
func (vm *VM) Call(ctx context.Context, fn string, args []Value) (Value, *errs.Error)
func (vm *VM) CallFunction(ctx context.Context, index uint16, args []Value) (Value, *errs.Error)
func (vm *VM) Clone() *VM
func (vm *VM) Module() *Module
func (vm *VM) Limits() Limits

// Developer tools
func Disassemble(m *Module) string
func ResolveSource(mod *Module, fn string, pc uint32) (file string, line uint32)

// Assembler helper (one function's code; labels and jump fixups)
type Assembler struct{ /* ... */ }
func NewAssembler() *Assembler
func (a *Assembler) Len() int
func (a *Assembler) Label(name string) *Assembler
func (a *Assembler) Op(op byte) *Assembler                 // zero-operand opcodes
func (a *Assembler) ConstNull() *Assembler
func (a *Assembler) ConstBool(v bool) *Assembler
func (a *Assembler) ConstI64(v int64) *Assembler
func (a *Assembler) ConstStr(constIndex uint32) *Assembler
func (a *Assembler) ConstBytes(constIndex uint32) *Assembler
func (a *Assembler) LoadLocal(slot uint16) *Assembler
func (a *Assembler) StoreLocal(slot uint16) *Assembler
func (a *Assembler) ListNew(n uint32) *Assembler
func (a *Assembler) MapNew(n uint32) *Assembler
func (a *Assembler) Call(funcIndex uint16) *Assembler
func (a *Assembler) CallHost(nameConst, argc uint16) *Assembler
func (a *Assembler) Jump(label string) *Assembler
func (a *Assembler) JumpIfFalse(label string) *Assembler
func (a *Assembler) JumpIfTrue(label string) *Assembler
func (a *Assembler) Resolve() ([]byte, error)
```

`Validate`, `Decode` and `Encode` use `*errs.Error{Code: PLUGIN_INVALID}` for
malformed modules. `Decode` is strict: bad magic, a version other than 1,
non-zero flags, truncated sections, trailing bytes, duplicate export names,
duplicate map keys in a constant, unknown value kinds, and any verifier
failure are rejected. `Decode` copies code, bytes and strings out of the input
buffer, so callers may reuse the input after it returns.

`New` validates the module and clamps limits with `Limits.Normalize`.
A VM is immutable after `New`: `Call`/`CallFunction` allocate all per-call
state internally, so one VM can be used concurrently as long as the injected
`HostCall` is safe for the concurrency the caller allows. `Clone` returns a separate VM handle sharing the
immutable module, normalized limits and host callback; all per-call state is
still created inside `Call`. Construct another VM with `New` if different
limits or a different host callback are required. Modules passed to `New`
must not be mutated afterward.

`Call` resolves `fn` first as an export name and then as a function name
(first match). An unknown name is `NOT_FOUND`. The argument count must equal
the function's `Args` exactly, otherwise `INVALID_ARGUMENT`. Arguments are
deep-copied into locals `0..Args-1`; remaining locals are null. Arguments and
results copy bytes and container nodes, so VM state cannot be mutated by the
caller and vice versa.

## Binary format and verifier

The encoding is exactly the big-endian layout in `docs/interfaces.md`:

```
"NVM1" | u16 version=1 | u16 flags=0
string name
u32 const_count | value*
u32 function_count | (string name, u16 argc, u16 locals, u32 code_len, code)*
u32 export_count | (string name, u16 function_index)*
u32 source_count | (u16 func, u32 pc, string file, u32 line)*
```

`string` is `u16 length + bytes`. A value is `u8 kind` plus: 0 null, 1 false,
2 true, 3 `i64`, 4 string, 5 `u32 length + bytes`, 6 list
(`u32 count + value*`), 7 map (`u32 count + (string key, value)*`). List and
map constants are fully supported by `Encode`, `Decode` and `Validate`.

Container constants are validated and round-tripped, but the frozen opcodes
`STR` and `BYTES` only accept string and bytes constants respectively. There
is no opcode that pushes a list/map constant; compilers must build list and
map literals with `LIST_NEW`/`MAP_NEW`. (Should a future opcode push a
container constant, it must deep-copy it; the format's "immutable copies"
requirement is preserved by never exposing module constants as mutable VM
values. The VM only ever stores constants as immutable strings and bytes.)

Encoding is deterministic: export entries and map-constant keys are sorted.
Nil and empty slices/maps cannot be distinguished by the wire format; decoded
sections with a zero count are nil, while decoded empty value containers are
non-nil empty values. `Encode` accepts either form.

The verifier enforces the frozen constants plus these additional conservative
limits:

| Limit | Value |
|---|---|
| module / input size | `MaxModuleBytes` (16 MiB) |
| functions | `MaxFuncs` (4096) |
| constants | `MaxConsts` (65535) |
| locals per function | `MaxLocals` (4096) |
| static operand stack depth | `MaxStack` (256) |
| constant value nodes in the pool | 65536 |
| constant nesting depth | 64 |
| exports | 65536 |
| source-map entries | 1,048,576 |
| boundary-crossing value nesting | 512 |
| value traversal nodes (size/clone/equality) | 1,048,576 |

Verifier rules:

* Magic, version (must be 1) and flags (must be 0); no trailing bytes.
* Section counts and string lengths fit their on-wire types and the limits.
* Constant pool kinds and nesting are valid; map keys fit `u16`.
* `Args <= Locals <= MaxLocals`; function `code_len` is non-zero and total code
  fits the module limit.
* Every instruction decodes, operands are in range, `BOOL` is 0/1, `STR`/`BYTES`
  indices reference constants of the matching kind, `CALL_HOST` names a string
  constant and `argc <= 256`, `LIST_NEW count <= 256`, `MAP_NEW count <= 128`.
* Jump targets are inside the body and land on instruction boundaries.
* Local slots `< Locals`; call indices `< len(Functions)`.
* The **last instruction** is `RET` (checking the last byte is not enough: an
  immediate operand can end in `0x45`).
* Abstract stack-height dataflow over reachable code: no underflow, no height
  above `MaxStack`, and all paths merging at the same instruction must have
  the same height. Unreachable instructions are still decoded and have their
  operands checked but are not height-analyzed.
* Exports reference existing functions; source-map entries reference existing
  functions and instruction-boundary PCs.

## Assembler

`Assembler` builds one function body. Emit operands with typed helpers and
zero-operand instructions with `Op(OpAdd)` etc. `Label` marks the current
offset; `Jump`, `JumpIfFalse` and `JumpIfTrue` emit placeholders fixed up by
`Resolve` to absolute instruction offsets.

`Resolve` returns a copy of the code and reports duplicate/empty labels,
unknown labels and `Op` misuse. It does **not** require the body to end with
`RET`; run `Validate` on the assembled module for full verification.

## Runtime semantics

Values are `null`, `bool`, `int` (signed 64-bit), `string`, `bytes`, `list`,
`map[string]Value`. Containers have reference semantics: `LIST_NEW`/`MAP_NEW`
store references to existing container values, `SET_INDEX` mutates the target
in place and returns it, and aliases observe the mutation.

Truthiness (`Value.Truthy`) is used by `NOT`, `JUMP_IF_FALSE` and
`JUMP_IF_TRUE`: null, false, 0, "", empty bytes/list/map are false; all other
values are true. Jump conditionals accept any value (not only bool).

| Opcode | Semantics |
|---|---|
| `NOP` | no effect |
| `NULL`, `BOOL u8`, `I64 i64` | push a literal |
| `STR u32`, `BYTES u32` | push the referenced string/bytes constant (immutable; shared) |
| `LOAD_LOCAL u16` / `STORE_LOCAL u16` | read/pop-into local slot |
| `POP` / `DUP` | discard top / duplicate top (DUP checks stack limit) |
| `ADD` | int+int (two's-complement wrap) or string+string concatenation; any other combination is a runtime error |
| `SUB`, `MUL` | ints; wrap on overflow |
| `DIV`, `MOD` | ints; division/modulo by zero is `PLUGIN_RUNTIME_ERROR`; `MIN_INT / -1` yields `MIN_INT`, `MIN_INT % -1` yields 0; modulo truncates toward zero |
| `CONCAT` | string+string or bytes+bytes; other combinations error; bytes result is a new slice |
| `NEG` | int negation (wrap) |
| `EQ`, `NE` | deep equality for every kind; cross-kind comparison is false/true; bytes compare by content; nil and empty containers are equal; node/depth budgets apply |
| `LT`, `LE`, `GT`, `GE` | int+int or string+string (lexicographic); anything else errors |
| `NOT` | `!Truthy` |
| `LIST_NEW n` | pop n values (bottom-to-top becomes list order `[0..n-1]`) |
| `MAP_NEW n` | pop n key/value pairs in key,value order (bottom-to-top); keys must be strings; duplicate keys: last wins |
| `INDEX` | map: string key, missing key returns null; list: int key, bounds-checked; string: int **rune** index, returns the one-rune substring; bytes: int index, returns the byte as an int. Wrong types/bounds are runtime errors |
| `SET_INDEX` | pop value, key, obj; list: int key in range; map: string key (insert allowed); mutates and pushes obj. Wrong target/key types or list bounds are runtime errors. String/bytes are not mutable |
| `LEN` | string = rune count; bytes/list/map = element/entry count; other kinds error |
| `JUMP u32` | absolute pc inside the function |
| `JUMP_IF_FALSE/TRUE u32` | pop a value; test truthiness; branch or fall through |
| `CALL u16` | pop `callee.Args` arguments (in order), invoke, push one result; call depth is limited |
| `CALL_HOST u16,u16` | pop `argc` arguments and call the injected host callback with the string constant name |
| `RET` | pop and return the top value |
| `THROW` | pop a string message and return `PLUGIN_RUNTIME_ERROR` with that message |

`CALL_HOST` details:

* The host receives a **deep copy** of the arguments; it cannot mutate VM
  values through them. The host's result is deep-copied before entering the VM;
  mutating the result later on the host side does not affect the VM.
* The callback signature only exposes `(ctx, name, args)`. Plugin identity,
  permissions and the request context are injected by the core bridge and are
  never visible to the VM.
* The callback gets the invocation context, which carries the per-call timeout
  and any parent cancellation. The VM checks it before/after the host call and
  every 64 instructions. A host implementation that ignores `ctx` cannot be
  preempted by the VM; it must honor the context itself.
* Host errors abort the call with their code and message preserved. An error
  with an empty code is converted to `PLUGIN_HOST_DENIED`; an empty message is
  filled in.
* A host result larger than `Limits.MaxOutput` fails with
  `PLUGIN_MEMORY_LIMIT` (message mentions the output limit). A nil host
  produces `PLUGIN_HOST_DENIED`.

`THROW` with a non-string value is a runtime error; a thrown empty string is
reported with a default message.

### Cycles and shared references

Because containers use reference semantics, a program can create a cyclic
value (for example by setting a list's element to itself). Operations that do
not traverse containers (`LEN`, `INDEX`, `SET_INDEX`, arithmetic) work normally.
Every operation that traverses a value graph—`EQ`/`NE`, argument/host/result
copying, and the final output-size check—is depth- and node-budgeted and returns
`PLUGIN_RUNTIME_ERROR` for cyclic, excessively nested, or exponentially shared
values instead of recursing forever. Such values can never cross the VM/host
or caller/VM boundary.

## Limits and error codes

`Limits.Normalize` clamps each field: fuel `0` or `> MaxFuel` becomes 1,000,000;
stack depth `<= 0` or `> MaxStack` becomes 256; memory `<= 0` or `> 4 MiB`
becomes 4 MiB; timeout `<= 0` defaults to 5s and values above 5 minutes are
clamped to 5 minutes; max output `<= 0` or `> 1 MiB` becomes 1 MiB. The maximum
memory/output caps are the documented 4 MiB/1 MiB.

* **Fuel**: one unit per executed instruction, shared by all frames of the call
  (including nested calls). Exhaustion returns `PLUGIN_FUEL_EXHAUSTED` before
  executing the next instruction.
* **Operand stack**: each frame's stack may hold at most `Limits.StackDepth`
  values; exceeding it returns `PLUGIN_STACK_OVERFLOW`. The static verifier also
  enforces `MaxStack`.
* **Call depth**: the top-level call is depth 1; a `CALL` at depth
  `MaxFuncDepth` (64) fails with `PLUGIN_STACK_OVERFLOW`.
* **Time**: each call uses `context.WithTimeout`. Deadline expiry returns
  `PLUGIN_TIMEOUT`; parent cancellation returns `TASK_CANCELLED`. Checks happen
  periodically (every 64 instructions) and around host calls.
* **Memory**: an approximate, monotonic (never-credited) allocation counter for
  heap-sized values, bounded by `Limits.MemoryBytes`; exceeding it returns
  `PLUGIN_MEMORY_LIMIT`. Charged allocations:
  * top-level argument clones: full `Value.Size`-equivalent per argument;
  * `LIST_NEW`: `16 + 96*n`; `MAP_NEW`: `16 + 160*n`;
  * string/bytes `ADD`/`CONCAT` results: `16 + length` before allocation;
  * `SET_INDEX` map: a new map (16) and new keys (`16 + key length`);
  * host argument clones: full value size; host results: full value size.
  Locals, operand-stack slots and module constants are not charged. Because
  accounting is monotonic, loops that allocate temporary strings/lists can hit
  the memory limit even though GC would reclaim them.
* **Output size**: at the top-level return and for every host result, the
  value's approximate serialized size is compared with `Limits.MaxOutput`.
  Exceeding it returns `PLUGIN_MEMORY_LIMIT` with an "output limit" message.
  The approximation is the same 16-byte-per-scalar + container/string/bytes
  estimate used by `Value.Size`; a limit below 16 therefore rejects even an
  integer result.
* **Panic isolation**: any panic (including from a host callback) is recovered
  at the `Call` boundary and reported as `PLUGIN_RUNTIME_ERROR` with a
  `vm panic: ...` message. The VM remains usable afterwards.

Error codes used by this package: `PLUGIN_INVALID` (format/verifier),
`INVALID_ARGUMENT` (bad `Call` arguments/count), `NOT_FOUND` (unknown function
or export), `PLUGIN_FUEL_EXHAUSTED`, `PLUGIN_TIMEOUT`, `TASK_CANCELLED`,
`PLUGIN_MEMORY_LIMIT`, `PLUGIN_STACK_OVERFLOW`, `PLUGIN_RUNTIME_ERROR`,
`PLUGIN_HOST_DENIED`, and any code/message returned by a host callback.

## Developer tools

`Disassemble` prints a stable listing with constants (truncated previews),
functions and instructions with decoded operands, sorted exports and source-map
entries. Unknown/truncated bytes are printed as `.byte 0xNN`; it never panics.

`ResolveSource(mod, fn, pc)` resolves `fn` as a function name (preferred) or
export name and returns the file/line of the closest source-map entry at or
before `pc`. It returns `("", 0)` when no entry applies.

## Tests

```sh
go test ./internal/plugin/nvm
go vet ./internal/plugin/nvm
go test -race ./internal/plugin/nvm   # requires cgo/a C compiler
go test -run '^$' -bench BenchmarkSimpleCall -benchmem ./internal/plugin/nvm
```

The tests cover all constant kinds, deterministic encoding, malformed
magic/version/flags/truncation/trailing data, every verifier category
(jump/local/function/const/stack/source-map), assembler fixups, arithmetic,
comparisons, truthiness, control flow, loops, fuel exhaustion, recursion and
call-depth overflow, operand-stack overflow, timeout and cancellation, memory
and output limits, host argument/result isolation, host error preservation,
panic isolation, cycles/DAG safety, concurrent calls, disassembly/source
resolution, the pure-stdlib import whitelist, and bounded allocations for a
simple call. `BenchmarkSimpleCall` reports per-call time/bytes/allocs.
