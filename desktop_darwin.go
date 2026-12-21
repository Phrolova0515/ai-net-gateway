package main

import (
	"fmt"
	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"os"
	"structs"
)

type rect struct {
	_                   structs.HostLayout
	X, Y, Width, Height float64
}

var sel = objc.RegisterName

func class(name string) objc.ID { return objc.ID(objc.GetClass(name)) }
func str(s string) objc.ID      { return class("NSString").Send(sel("stringWithUTF8String:"), s) }
func cocoa(name string) error {
	_, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_GLOBAL|purego.RTLD_LAZY)
	return err
}
func showError(err error) {
	if cocoa("Cocoa") != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	alert := class("NSAlert").Send(sel("new"))
	alert.Send(sel("setMessageText:"), str("AI Net"))
	alert.Send(sel("setInformativeText:"), str(err.Error()))
	alert.Send(sel("runModal"))
}
func desktop(dir, address string, wake, quit <-chan struct{}) error {
	if err := cocoa("Cocoa"); err != nil {
		return err
	}
	if err := cocoa("WebKit"); err != nil {
		return err
	}
	pool := class("NSAutoreleasePool").Send(sel("new"))
	defer pool.Send(sel("drain"))
	app := class("NSApplication").Send(sel("sharedApplication"))
	app.Send(sel("setActivationPolicy:"), 0)
	frame := rect{Width: 1190, Height: 770}
	win := class("NSWindow").Send(sel("alloc")).Send(sel("initWithContentRect:styleMask:backing:defer:"), frame, 15, 2, false)
	win.Send(sel("setReleasedWhenClosed:"), false)
	win.Send(sel("setTitle:"), str("AI Net"))
	win.Send(sel("center"))
	web := class("WKWebView").Send(sel("alloc")).Send(sel("initWithFrame:configuration:"), frame, class("WKWebViewConfiguration").Send(sel("new")))
	win.Send(sel("setContentView:"), web)
	url := class("NSURL").Send(sel("URLWithString:"), str(address))
	web.Send(sel("loadRequest:"), class("NSURLRequest").Send(sel("requestWithURL:"), url))
	open := func() {
		win.Send(sel("makeKeyAndOrderFront:"), objc.ID(0))
		app.Send(sel("activateIgnoringOtherApps:"), true)
	}
	delegate, err := objc.RegisterClass("AINetDelegate", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{
		{Cmd: sel("show:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) { open() }},
		{Cmd: sel("exit:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) { app.Send(sel("stop:"), objc.ID(0)) }},
		{Cmd: sel("applicationShouldHandleReopen:hasVisibleWindows:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, _ bool) bool { open(); return true }},
	})
	if err != nil {
		return err
	}
	target := objc.ID(delegate).Send(sel("new"))
	app.Send(sel("setDelegate:"), target)
	menu := class("NSMenu").Send(sel("new"))
	item := func(m objc.ID, title, action, key string) objc.ID {
		return m.Send(sel("addItemWithTitle:action:keyEquivalent:"), str(title), sel(action), str(key))
	}
	item(menu, "打开 AI Net", "show:", "").Send(sel("setTarget:"), target)
	item(menu, "退出 AI Net", "exit:", "q").Send(sel("setTarget:"), target)
	mainMenu := class("NSMenu").Send(sel("new"))
	item(mainMenu, "AI Net", "show:", "").Send(sel("setSubmenu:"), menu)
	edit := class("NSMenu").Send(sel("new"))
	edit.Send(sel("setTitle:"), str("编辑"))
	item(mainMenu, "编辑", "show:", "").Send(sel("setSubmenu:"), edit)
	item(edit, "剪切", "cut:", "x")
	item(edit, "复制", "copy:", "c")
	item(edit, "粘贴", "paste:", "v")
	item(edit, "全选", "selectAll:", "a")
	app.Send(sel("setMainMenu:"), mainMenu)
	status := class("NSStatusBar").Send(sel("systemStatusBar")).Send(sel("statusItemWithLength:"), float64(-1))
	status.Send(sel("button")).Send(sel("setTitle:"), str("AI Net"))
	status.Send(sel("setMenu:"), menu.Send(sel("copy")))
	open()
	go func() {
		for {
			action := "show:"
			select {
			case <-wake:
			case <-quit:
				action = "exit:"
			}
			target.Send(sel("performSelectorOnMainThread:withObject:waitUntilDone:"), sel(action), objc.ID(0), false)
			if action == "exit:" {
				return
			}
		}
	}()
	app.Send(sel("run"))
	return nil
}
