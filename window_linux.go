package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ebitengine/purego"
)

func init() { runtime.LockOSThread() }

func loadDesktopLibrary(names ...string) (uintptr, error) {
	for _, name := range names {
		handle, err := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err == nil {
			return handle, nil
		}
	}
	return 0, fmt.Errorf("install the desktop runtime providing %s", names[0])
}

func showWindow(address string) error {
	gtk, err := loadDesktopLibrary("libgtk-3.so.0")
	if err != nil {
		return err
	}
	webkit, err := loadDesktopLibrary("libwebkit2gtk-4.1.so.0", "libwebkit2gtk-4.0.so.37")
	if err != nil {
		return err
	}

	var initCheck func(uintptr, uintptr) int32
	var setName, setAppName, setIcon func(string)
	var newWindow func(int32) uintptr
	var setTitle func(uintptr, string)
	var setSize func(uintptr, int32, int32)
	var add func(uintptr, uintptr)
	var show, focus func(uintptr)
	var mainLoop, quit func()
	var connect func(uintptr, string, uintptr, uintptr, uintptr, uint32) uint64
	purego.RegisterLibFunc(&initCheck, gtk, "gtk_init_check")
	purego.RegisterLibFunc(&setName, gtk, "g_set_prgname")
	purego.RegisterLibFunc(&setAppName, gtk, "g_set_application_name")
	purego.RegisterLibFunc(&setIcon, gtk, "gtk_window_set_default_icon_name")
	purego.RegisterLibFunc(&newWindow, gtk, "gtk_window_new")
	purego.RegisterLibFunc(&setTitle, gtk, "gtk_window_set_title")
	purego.RegisterLibFunc(&setSize, gtk, "gtk_window_set_default_size")
	purego.RegisterLibFunc(&add, gtk, "gtk_container_add")
	purego.RegisterLibFunc(&show, gtk, "gtk_widget_show_all")
	purego.RegisterLibFunc(&focus, gtk, "gtk_widget_grab_focus")
	purego.RegisterLibFunc(&mainLoop, gtk, "gtk_main")
	purego.RegisterLibFunc(&quit, gtk, "gtk_main_quit")
	purego.RegisterLibFunc(&connect, gtk, "g_signal_connect_data")

	setName("taskcrumb")
	setAppName("Task Crumb")
	if initCheck(0, 0) == 0 {
		return fmt.Errorf("GTK could not connect to the desktop display")
	}
	setIcon("taskcrumb")
	window := newWindow(0)
	setTitle(window, "Task Crumb")
	setSize(window, 1200, 800)

	var newManager func(string, string, string, string, uintptr) uintptr
	var newContext, newView func(uintptr) uintptr
	var load func(uintptr, string)
	purego.RegisterLibFunc(&newManager, webkit, "webkit_website_data_manager_new")
	purego.RegisterLibFunc(&newContext, webkit, "webkit_web_context_new_with_website_data_manager")
	purego.RegisterLibFunc(&newView, webkit, "webkit_web_view_new_with_context")
	purego.RegisterLibFunc(&load, webkit, "webkit_web_view_load_uri")
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	data := filepath.Join(env("XDG_DATA_HOME", filepath.Join(home, ".local", "share")), "taskcrumb", "webview")
	manager := newManager("base-data-directory", data, "base-cache-directory", filepath.Join(cache, "taskcrumb", "webview"), 0)
	context := newContext(manager)
	view := newView(context)
	registerSaveDialog(gtk, webkit, context, window, connect)
	connect(window, "destroy", purego.NewCallback(func(window, data uintptr) { quit() }), 0, 0, 0)
	add(window, view)
	show(window)
	focus(view)
	load(view, address)
	mainLoop()
	return nil
}

func registerSaveDialog(gtk, webkit, context, window uintptr, connect func(uintptr, string, uintptr, uintptr, uintptr, uint32) uint64) {
	var chooser func(string, uintptr, int32, string, string) uintptr
	var setName func(uintptr, string)
	var confirm func(uintptr, int32)
	var run func(uintptr) int32
	var filename func(uintptr) uintptr
	var free, unref, cancel func(uintptr)
	var allowOverwrite func(uintptr, int32)
	var destination func(uintptr, uintptr)
	purego.RegisterLibFunc(&chooser, gtk, "gtk_file_chooser_native_new")
	purego.RegisterLibFunc(&setName, gtk, "gtk_file_chooser_set_current_name")
	purego.RegisterLibFunc(&confirm, gtk, "gtk_file_chooser_set_do_overwrite_confirmation")
	purego.RegisterLibFunc(&run, gtk, "gtk_native_dialog_run")
	purego.RegisterLibFunc(&filename, gtk, "gtk_file_chooser_get_filename")
	purego.RegisterLibFunc(&free, gtk, "g_free")
	purego.RegisterLibFunc(&unref, gtk, "g_object_unref")
	purego.RegisterLibFunc(&cancel, webkit, "webkit_download_cancel")
	purego.RegisterLibFunc(&allowOverwrite, webkit, "webkit_download_set_allow_overwrite")
	purego.RegisterLibFunc(&destination, webkit, "webkit_download_set_destination")
	var fileURI func(uintptr, uintptr, uintptr) uintptr
	purego.RegisterLibFunc(&fileURI, gtk, "g_filename_to_uri")
	decide := purego.NewCallback(func(download, suggested, data uintptr) int32 {
		dialog := chooser("Save Task Crumb export", window, 1, "Save", "Cancel")
		defer unref(dialog)
		setName(dialog, "taskcrumb.sqlite")
		confirm(dialog, 1)
		if run(dialog) == -3 { // GTK_RESPONSE_ACCEPT
			name := filename(dialog)
			if name != 0 {
				defer free(name)
				allowOverwrite(download, 1)
				uri := fileURI(name, 0, 0)
				if uri == 0 {
					cancel(download)
					return 1
				}
				defer free(uri)
				destination(download, uri)
				return 1
			}
		}
		cancel(download)
		return 1
	})
	connect(context, "download-started", purego.NewCallback(func(context, download, data uintptr) {
		connect(download, "decide-destination", decide, 0, 0, 0)
	}), 0, 0, 0)
}
