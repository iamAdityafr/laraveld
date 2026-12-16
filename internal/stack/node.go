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

const (
	runScript    = "run"
	pnpmLockfile = "pnpm-lock.yaml"
	yarnLockfile = "yarn.lock"
)

//nolint:gochecknoglobals // the lockfile table NodePackageManager checks, in order
var lockfiles = []struct {
	name    string
	manager PackageManager
}{
	{name: pnpmLockfile, manager: PNPM},
	{name: yarnLockfile, manager: Yarn},
	{name: "bun.lock", manager: Bun},
	{name: "bun.lockb", manager: Bun},
}

// NodePackageManager is the package manager whose lockfile app has: pnpm,
// yarn or bun, else npm.
func NodePackageManager(app fs.FS) PackageManager {
	for _, lockfile := range lockfiles {
		_, err := fs.Stat(app, lockfile.name)
		if err == nil {
			return lockfile.manager
		}
	}

	return NPM
}
