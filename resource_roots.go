package main

import (
	"os"
	"path/filepath"
	"runtime"
)

func isPackagedApplication() bool {
	return packagedBuild
}

func applicationResourceRoot() string {
	executable, err := os.Executable()
	if err != nil {
		executable = ""
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		workingDirectory = ""
	}
	return applicationResourceRootFor(packagedBuild, runtime.GOOS, executable, workingDirectory)
}

func applicationResourceRootFor(packaged bool, goos, executable, workingDirectory string) string {
	if !packaged {
		if workingDirectory != "" {
			return workingDirectory
		}
		if executable != "" {
			return filepath.Dir(executable)
		}
		return ""
	}

	if executable == "" || !filepath.IsAbs(executable) {
		return ""
	}
	switch goos {
	case "darwin":
		macOSDirectory := filepath.Dir(executable)
		contentsDirectory := filepath.Dir(macOSDirectory)
		if filepath.Base(macOSDirectory) != "MacOS" || filepath.Base(contentsDirectory) != "Contents" {
			return ""
		}
		return filepath.Join(contentsDirectory, "Resources")
	case "windows", "linux":
		return filepath.Join(filepath.Dir(executable), "resources")
	default:
		return ""
	}
}

// applicationBundleRootFor returns the folder that holds the application
// whose bundled resources are in resourceRoot: the .app bundle of a packaged
// macOS build, the executable's folder of another packaged build, and the
// resource root itself, the checkout, of a development build. The agent's
// file tools never reach it (research R10).
func applicationBundleRootFor(packaged bool, goos, resourceRoot string) string {
	if !packaged || resourceRoot == "" {
		return resourceRoot
	}
	if goos == "darwin" {
		return filepath.Dir(filepath.Dir(resourceRoot))
	}
	return filepath.Dir(resourceRoot)
}
