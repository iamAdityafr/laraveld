package stack

import "io/fs"

// PackageManager is a Node package manager command.
type PackageManager string

// The package managers NodePackageManager picks from.
const (
	NPM  PackageManager = "npm"
	PNPM PackageManager = "pnpm"
	Yarn PackageManager = "yarn"
	Bun  PackageManager = "bun"
)

const runScript = "run"

//nolint:gochecknoglobals // the lockfile table NodePackageManager checks, in order
var lockfiles = []struct {
	name    string
	manager PackageManager
}{
	{name: "pnpm-lock.yaml", manager: PNPM},
	{name: "yarn.lock", manager: Yarn},
	{name: "bun.lock", manager: Bun},
	{name: "bun.lockb", manager: Bun},
}

// NodePackageManager is the package manager whose lockfile app has: pnpm,
// yarn or bun, else npm.
func NodePackageManager(app fs.FS) PackageManager {
	for _, lockfile := range lockfiles {
		if _, err := fs.Stat(app, lockfile.name); err == nil {
			return lockfile.manager
		}
	}

	return NPM
}
