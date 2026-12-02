package main

import (
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/aicouncil/aicouncil/internal/backup"
)

func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: aicouncil-admin backup|restore [flags]")
	}
	key, e := hex.DecodeString(os.Getenv("AICOUNCIL_BACKUP_KEY"))
	if e != nil || len(key) != 32 {
		return errors.New("AICOUNCIL_BACKUP_KEY must be 64 hex characters")
	}
	switch args[0] {
	case "backup":
		f := flag.NewFlagSet("backup", flag.ContinueOnError)
		db := f.String("db", ".data/council.db", "SQLite database")
		art := f.String("artifacts", ".data/artifacts", "artifact directory")
		workspace := f.String("workspace", "", "workspace root to include in the encrypted snapshot")
		runnerDB := f.String("runner-db", "", "Runner idempotency database to include in the encrypted snapshot")
		out := f.String("out", "", "new encrypted archive path")
		if e = f.Parse(args[1:]); e != nil {
			return e
		}
		if *out == "" {
			return errors.New("--out is required")
		}
		if *workspace != "" && *runnerDB != "" {
			return backup.CreateWithWorkspaceAndRunnerDB(*db, *art, *workspace, *runnerDB, *out, key)
		}
		if *workspace != "" {
			return backup.CreateWithWorkspace(*db, *art, *workspace, *out, key)
		}
		return backup.Create(*db, *art, *out, key)
	case "restore":
		f := flag.NewFlagSet("restore", flag.ContinueOnError)
		in := f.String("in", "", "encrypted archive")
		dest := f.String("dest", "", "new isolated directory")
		requireWorkspace := f.Bool("require-workspace", false, "reject archives without a workspace snapshot")
		requireRunnerDB := f.Bool("require-runner-db", false, "reject archives without a Runner database snapshot")
		if e = f.Parse(args[1:]); e != nil {
			return e
		}
		return backup.Restore(*in, *dest, key, *requireWorkspace, *requireRunnerDB)
	default:
		return errors.New("usage: aicouncil-admin backup|restore [flags]")
	}
}
