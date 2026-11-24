package main

import (
	"fmt"
	webview "github.com/jchv/go-webview2"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"unsafe"
)

func showWindow(address string) error {
	version, err := webviewloader.GetInstalledVersion()
	if err != nil || version == "" {
		message, _ := windows.UTF16PtrFromString("Install Microsoft Edge WebView2 Runtime to open the Task Crumb desktop window.")
		title, _ := windows.UTF16PtrFromString("Task Crumb")
		windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(message)), uintptr(unsafe.Pointer(title)), 0x10)
		return fmt.Errorf("Microsoft Edge WebView2 Runtime unavailable: %v", err)
	}
	profile, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	w := webview.NewWithOptions(webview.WebViewOptions{
		DataPath: filepath.Join(profile, "Task Crumb", "WebView2"), AutoFocus: true,
		WindowOptions: webview.WindowOptions{Title: "Task Crumb", Width: 1200, Height: 800, Center: true},
	})
	if w == nil {
		return fmt.Errorf("failed to create the WebView2 window")
	}
	defer w.Destroy()
	w.Navigate(address)
	w.Run()
	return nil
}
