package main

import (
	"fmt"
	"net/url"
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// AppKit must run on the original OS thread of the window process.
func init() { runtime.LockOSThread() }

func message(receiver objc.ID, selector string, args ...any) objc.ID {
	return receiver.Send(objc.RegisterName(selector), args...)
}
func cocoaClass(name string) objc.ID { return objc.ID(objc.GetClass(name)) }
func cocoaString(value string) objc.ID {
	return message(cocoaClass("NSString"), "stringWithUTF8String:", value)
}

// WebKit supplies these completion blocks. Both delegates take exactly one
// pointer-sized argument (the policy integer or an NSArray of chosen URLs).
// The invoke pointer follows the class, flags and reserved fields in Apple's block ABI.
type cocoaCompletion struct {
	class           uintptr
	flags, reserved int32
	invoke          uintptr
}

func (block *cocoaCompletion) complete(value uintptr) {
	var invoke func(*cocoaCompletion, uintptr)
	purego.RegisterFunc(&invoke, block.invoke)
	invoke(block, value)
}

func showWindow(address string) error {
	for _, name := range []string{"AppKit", "WebKit"} {
		if _, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
			return err
		}
	}
	pool := message(cocoaClass("NSAutoreleasePool"), "new")
	defer message(pool, "drain")
	app := message(cocoaClass("NSApplication"), "sharedApplication")
	message(app, "setActivationPolicy:", 0)
	origin, err := url.Parse(address)
	if err != nil {
		return err
	}
	closeWindow := func(self objc.ID, cmd objc.SEL, note objc.ID) { message(app, "stop:", objc.ID(0)) }
	chooseFile := func(self objc.ID, cmd objc.SEL, view, params, frame objc.ID, completion unsafe.Pointer) {
		panel := message(cocoaClass("NSOpenPanel"), "openPanel")
		message(panel, "setCanChooseDirectories:", false)
		var files objc.ID
		if message(panel, "runModal") == 1 {
			files = message(panel, "URLs")
		}
		(*cocoaCompletion)(completion).complete(uintptr(files))
	}
	navigation := func(self objc.ID, cmd objc.SEL, view, action objc.ID, completion unsafe.Pointer) {
		target := message(message(action, "request"), "URL")
		raw := objc.Send[string](message(target, "absoluteString"), objc.RegisterName("UTF8String"))
		link, err := url.Parse(raw)
		block := (*cocoaCompletion)(completion)
		if err != nil || link.Scheme != origin.Scheme || link.Host != origin.Host {
			block.complete(0)
			return
		}
		if link.Path != "/api/export" {
			block.complete(1)
			return
		}
		block.complete(0)
		panel := message(cocoaClass("NSSavePanel"), "savePanel")
		message(panel, "setNameFieldStringValue:", cocoaString("taskcrumb.sqlite"))
		if message(panel, "runModal") != 1 {
			return
		}
		data := message(cocoaClass("NSData"), "dataWithContentsOfURL:", target)
		if data == 0 || !objc.Send[bool](data, objc.RegisterName("writeToURL:atomically:"), message(panel, "URL"), true) {
			alert := message(cocoaClass("NSAlert"), "new")
			message(alert, "setMessageText:", cocoaString("Could not save the board export."))
			message(alert, "runModal")
			message(alert, "release")
		}
	}
	delegateClass, err := objc.RegisterClass("TaskCrumbWindowDelegate", objc.GetClass("NSObject"),
		[]*objc.Protocol{objc.GetProtocol("NSWindowDelegate"), objc.GetProtocol("WKUIDelegate"), objc.GetProtocol("WKNavigationDelegate")}, nil,
		[]objc.MethodDef{
			{Cmd: objc.RegisterName("windowWillClose:"), Fn: closeWindow},
			{Cmd: objc.RegisterName("webView:runOpenPanelWithParameters:initiatedByFrame:completionHandler:"), Fn: chooseFile},
			{Cmd: objc.RegisterName("webView:decidePolicyForNavigationAction:decisionHandler:"), Fn: navigation},
		})
	if err != nil {
		return err
	}
	delegate := message(objc.ID(delegateClass), "new")
	frame := struct{ X, Y, Width, Height float64 }{0, 0, 1200, 800}
	// Titled, closable, miniaturizable and resizable, with a buffered backing store.
	window := message(message(cocoaClass("NSWindow"), "alloc"), "initWithContentRect:styleMask:backing:defer:", frame, 15, 2, false)
	config := message(cocoaClass("WKWebViewConfiguration"), "new")
	view := message(message(cocoaClass("WKWebView"), "alloc"), "initWithFrame:configuration:", frame, config)
	if window == 0 || view == 0 {
		return fmt.Errorf("could not create the Task Crumb WebKit window")
	}
	message(window, "setReleasedWhenClosed:", false)
	message(window, "setTitle:", cocoaString("Task Crumb"))
	message(window, "setDelegate:", delegate)
	message(view, "setUIDelegate:", delegate)
	message(view, "setNavigationDelegate:", delegate)
	message(window, "setContentView:", view)
	message(window, "center")
	message(window, "makeKeyAndOrderFront:", objc.ID(0))
	message(app, "activateIgnoringOtherApps:", true)
	target := message(cocoaClass("NSURL"), "URLWithString:", cocoaString(address))
	message(view, "loadRequest:", message(cocoaClass("NSURLRequest"), "requestWithURL:", target))
	message(app, "run")
	return nil
}
