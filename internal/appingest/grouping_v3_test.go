package appingest

import (
	"strings"
	"testing"

	"supermetry/internal/apprules"
)

func anon(fn, file, line string, lineno, colno int) Frame {
	return Frame{Function: fn, Filename: file, ContextLine: line, Lineno: lineno, Colno: colno, InApp: true}
}

func group(b Body) Grouping { return Group(Event{Kind: "error"}, b, nil, nil) }

func TestGroupingV3SplitsAnonymousFunctionsBySourceLine(t *testing.T) {
	a := group(bodyWith("Error", "payment gateway timeout", anon("?", "src/cart.js", "  throw new Error('payment gateway timeout')", 10, 9)))
	b := group(bodyWith("Error", "user has no email", anon("?", "src/cart.js", "  throw new Error('user has no email')", 20, 9)))
	if a.Fingerprint == b.Fingerprint || a.Version != GroupingVersionV3 {
		t.Fatalf("two errors in one group (version %d)", a.Version)
	}
	if a.Alias == "" || a.Alias != b.Alias {
		t.Fatalf("both must carry the one version 2 key they shared: %v %v", a.Alias, b.Alias)
	}
	// Lines added above, a new indentation, another browser's name for the same
	// function and another value do not regroup.
	for _, f := range []Frame{
		anon("?", "src/cart.js", "  throw new Error('payment gateway timeout')", 310, 9),
		anon("<anonymous>", "src/cart.js", "\t\tthrow new Error('payment gateway timeout')", 11, 3),
		anon("HTMLButtonElement.<anonymous>", "src/cart.js", "throw new Error('payment gateway timeout')", 11, 3),
	} {
		if got := group(bodyWith("Error", "other", f)); got.Fingerprint != a.Fingerprint {
			t.Errorf("%+v regrouped", f)
		}
	}
}

func TestGroupingV3OnlyRefinesTheInnermostFrame(t *testing.T) {
	stack := func(callerLine string) Body {
		return bodyWith("Error", "x", anon("?", "src/a.js", callerLine, 3, 1), Frame{Module: "m", Function: "helper", Lineno: 9, InApp: true})
	}
	a, b := group(stack("one()")), group(stack("two()"))
	if a.Fingerprint != b.Fingerprint || a.Version != GroupingVersion || a.Alias != "" {
		t.Fatalf("a named function keeps its version 2 group whoever calls it: %+v %+v", a, b)
	}
}

func TestGroupingV3GeneratedCodeUsesTheErrorText(t *testing.T) {
	b := func(value, file string, lineno, colno int, line string) string {
		g := group(bodyWith("Error", value, anon("?", file, line, lineno, colno)))
		if g.Version != GroupingVersionV3 {
			t.Fatalf("version %d", g.Version)
		}
		return g.Fingerprint
	}
	long := strings.Repeat("var a=1;", 40)
	want := b("payment gateway timeout", "assets/index-BcD3f9a1.js", 1, 48211, "")
	for name, got := range map[string]string{
		"next release":   b("payment gateway timeout", "assets/index-Xy9Zk2Lm.js", 1, 50999, ""),
		"cut long line":  b("payment gateway timeout", "assets/index-Xy9Zk2Lm.js", 1, 12, long),
		"snipped line":   b("payment gateway timeout", "assets/index-Xy9Zk2Lm.js", 1, 12, "{snip} e=>{throw e} {snip}"),
		"short chunk":    b("payment gateway timeout", "assets/index-Xy9Zk2Lm.js", 2, 12, "const e=()=>{throw t}"),
		"no digits hash": b("payment gateway timeout", "assets/index-DiwrgTda.js", 1, 999, ""),
	} {
		if got != want {
			t.Errorf("%s: the same error split", name)
		}
	}
	if b("user has no email", "assets/index-BcD3f9a1.js", 1, 300, "") == want {
		t.Error("different errors merged")
	}
	if b("payment gateway timeout", "assets/admin-BcD3f9a1.js", 1, 48211, "") == want {
		t.Error("different bundles merged")
	}
	if b("Loading chunk 12 failed (assets/a-BcD3f9a1.js) at 0xdeadbeef12", "app.js", 1, 9000, "") !=
		b("Loading chunk 7 failed (assets/a-Qx77f9a1.js) at 0xfeedbeef34", "app.js", 1, 9000, "") {
		t.Error("ids, hashes and addresses in the text must not split")
	}
}

func TestBuildHashIsNotAWord(t *testing.T) {
	for name, want := range map[string][2]string{ // strict, lenient
		"app.MyUserAccountController.js": {"app.MyUserAccountController.js", "app.MyUserAccountController.js"},
		"app.UserController.js":          {"app.UserController.js", "app.UserController.js"},
		"cart-component.js":              {"cart-component.js", "cart-component.js"},
		"index-BcD3f9a1.js":              {"index-#.js", "index-#.js"},
		"index-DiwrgTda.js":              {"index-DiwrgTda.js", "index-#.js"},
		"main.4f2a9c1b.chunk.js":         {"main.#.chunk.js", "main.#.chunk.js"},
		"a-Kd82hsLqP0aZx91mQwErTy.js":    {"a-#.js", "a-#.js"},
	} {
		if got := [2]string{replaceBuildHash(name, 3, 3), stripBuildHash(name)}; got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	in := func(file, line string) string {
		return group(bodyWith("Error", "failed", anon("?", file, line, 5, 3))).Fingerprint
	}
	if in("app.MyUserAccountController.js", "load(a)") == in("app.MyUserAccountController.js", "load(b)") {
		t.Error("two lines of a file with a long name merged")
	}
	if in("app.UserController.js", "throw err") == in("app.CartController.js", "throw err") {
		t.Error("one line in two files merged")
	}
}

func TestAnonymousFunction(t *testing.T) {
	for name, want := range map[string]bool{
		"?": true, "<anonymous>": true, "Object.<anonymous>": true, "Layer.?": true, "async ?": true, "eval": true,
		"anonymous": true, "HTMLButtonElement.<anonymous>": true, "<lambda>": true, "App\\Http\\{closure}": true,
		"{closure:App\\Cart::pay():12}": true, "?anon_0_": true, "</<": true,
		"": false, "handler": false, "Timeout._onTimeout": false, "Array.forEach": false, "<module>": false, "evaluate": false, "main.func1": false,
	} {
		if got := AnonymousFunction(Frame{Function: name, Colno: 1}); got != want {
			t.Errorf("AnonymousFunction(%q) = %v", name, got)
		}
	}
	if AnonymousFunction(Frame{Function: "eval", Module: "train", Lineno: 3}) {
		t.Error("a Python function called eval has a name")
	}
}

func TestGroupingV3LeavesNativeFramesAlone(t *testing.T) {
	g := group(bodyWith("SIGSEGV", "x", Frame{Package: "libgame.so", InstructionAddr: "0x1234", InApp: true}))
	if g.Version != GroupingVersion || g.Alias != "" {
		t.Fatalf("%+v", g)
	}
}

func messageBody(text string, frames ...Frame) Body {
	return Body{Message: text, Exceptions: []Exception{{Frames: frames, Thread: &Thread{}, ForMessage: true}}}
}

func TestGroupingV3MessageWithAThreadStack(t *testing.T) {
	log, a, b := frame("logError", true), frame("syncOrders", true), frame("syncUsers", true)
	plain := group(Body{Message: "sync failed"})
	viaA, viaB := group(messageBody("sync failed", a, log)), group(messageBody("sync failed", b, log))
	if viaA.Fingerprint != viaB.Fingerprint {
		t.Error("callers of a shared logging function split one message")
	}
	if group(messageBody("other text", a, log)).Fingerprint == viaA.Fingerprint {
		t.Error("different messages through one logging function merged")
	}
	if viaA.Alias != plain.Fingerprint {
		t.Error("the message's key without a stack must be an alias")
	}
	crash := func(frames ...Frame) string {
		return Group(Event{Kind: "crash"}, messageBody("cart is empty", frames...), nil, nil).Fingerprint
	}
	if crash(a, log) == crash(b, log) {
		t.Error("a panic in two handlers merged")
	}
}

func TestGroupingV3ExceptionWithAThreadStack(t *testing.T) {
	bare := bodyWith("Error", "boom")
	threaded := bodyWith("Error", "boom", frame("handler", true))
	threaded.Exceptions[0].Thread = &Thread{Crashed: true}
	g := group(threaded)
	if g.Version != GroupingVersionV3 || g.Alias != group(bare).Fingerprint {
		t.Fatalf("%+v", g)
	}
	if len(threaded.Exceptions[0].Frames) != 1 {
		t.Fatal("grouping changed the caller's body")
	}
	// Two errors reported from one place stay apart, as without the stack; the
	// numbers in their text do not count.
	via := func(value string) string {
		b := bodyWith("JobError", value, frame("reportFailure", true))
		b.Exceptions[0].Thread = &Thread{}
		return group(b).Fingerprint
	}
	if via("card declined") == via("mailbox full") {
		t.Error("two errors of one reporting function merged")
	}
	if via("order 12 failed") != via("order 9 failed") {
		t.Error("a number split one error")
	}
}

func TestGroupingV3RuleOnAThreadFrameSharesTheRulesGroup(t *testing.T) {
	set := ruleSet(t, apprules.GroupingRule{Matcher: "path", Value: "f.go", Fingerprint: "files"})
	exc := Group(Event{Kind: "error"}, bodyWith("E", "x", frame("h", true)), nil, set)
	msg := Group(Event{Kind: "error"}, messageBody("x", frame("h", true)), nil, set)
	if exc.Fingerprint != msg.Fingerprint || msg.Version != GroupingVersion || msg.Alias == "" {
		t.Fatalf("%+v / %+v", exc, msg)
	}
}

func TestGroupingV3BoundedForHostileInput(t *testing.T) {
	var frames []Frame
	for range 100 {
		frames = append(frames, anon("?", strings.Repeat("a-BcD3f9a1.js", 15), strings.Repeat("x ", 90), 1, 1))
	}
	b := messageBody(strings.Repeat("deadbeef1 ", 800), frames...)
	for range 9 {
		b.Exceptions = append(b.Exceptions, Exception{Type: "E", Value: strings.Repeat("a-BcD3f9a1.js ", 140), Frames: frames})
	}
	if g := group(b); g.Alias == "" || len(g.Fingerprint) != 64 {
		t.Fatalf("%+v", g)
	}
	// However long the inputs are, one frame's location is not.
	f := b.Exceptions[0].Frames[0]
	if n := len(anonymousLocation(f, b.Message)); n > len(f.Filename)+maxLocationText+2 {
		t.Fatalf("location of %d bytes", n)
	}
}
