package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/clix"
)

type AdminVerifyBackupCmd struct {
	Backup string `arg:"" help:"Backup to check: a directory that kazari admin backup wrote, an archive (.tar) it or the dashboard wrote, or - for an archive on standard input."`
}

// listed is how many hashes of each kind the text output names.
const listed = 20

var errDamaged = errors.New("the backup is damaged; keep the last backup that passes, and take a new one")

func (c *AdminVerifyBackupCmd) Run(r *runner) error {
	// An archive's database is checked from a copy, in $TMPDIR.
	opts := backup.VerifyOptions{Referenced: artifact.ReferencedBlobs, TempDir: os.TempDir()}
	var (
		v   backup.Verification
		err error
	)
	if c.Backup == "-" {
		if r.terminal() {
			return clix.Usagef("admin verify-backup: standard input is a terminal; redirect an archive to it, such as < kazari-backup.tar")
		}
		v, err = backup.VerifyArchive(r.Ctx, r.Stdin, opts)
	} else if fi, serr := os.Stat(c.Backup); serr != nil {
		return clix.Usagef("admin verify-backup: %v; name a directory or an archive that kazari admin backup wrote", serr)
	} else if fi.IsDir() {
		v, err = backup.Verify(r.Ctx, c.Backup, opts)
	} else {
		if fi.Mode().IsRegular() {
			if isDB, err := backup.IsDatabase(c.Backup); err == nil && isDB {
				return clix.Usagef("admin verify-backup: %s is a database copy, which holds no blobs; name a directory or an archive that kazari admin backup wrote", c.Backup)
			}
		}
		f, oerr := os.Open(c.Backup)
		if oerr != nil {
			return fmt.Errorf("admin verify-backup: %w", oerr)
		}
		defer f.Close()
		v, err = backup.VerifyArchive(r.Ctx, f, opts)
	}
	switch {
	case errors.Is(err, backup.ErrNotBackup):
		return clix.Usagef("admin verify-backup: %v; name a directory or an archive that kazari admin backup wrote", err)
	case errors.Is(err, backup.ErrLive):
		return clix.Usagef("admin verify-backup: %s is the data directory of a running server; check a backup of it instead", c.Backup)
	case errors.Is(err, context.Canceled):
		return errInterrupted
	case errors.Is(err, fs.ErrPermission):
		return clix.Usagef("admin verify-backup: %v; run it as the user that can read the backup, for example with sudo", err)
	case err != nil:
		return fmt.Errorf("admin verify-backup: %w", err)
	}
	if r.g.JSON {
		if err := r.PrintJSON(struct {
			OK bool `json:"ok"`
			backup.Verification
		}{v.OK(), v}); err != nil {
			return err
		}
	} else {
		writeVerification(r.Stdout, v)
	}
	if !v.OK() {
		return errDamaged
	}
	return nil
}

func writeVerification(w io.Writer, v backup.Verification) {
	if len(v.Integrity) == 0 {
		fmt.Fprintln(w, "database  sound")
	} else {
		fmt.Fprintf(w, "database  %d problems found by SQLite's integrity check:\n", len(v.Integrity))
		writeList(w, "", v.Integrity)
	}
	switch {
	case !v.BlobsChecked:
		fmt.Fprintln(w, "blobs     not checked: the database is too damaged to list them")
	case len(v.Missing) == 0 && len(v.Damaged) == 0:
		fmt.Fprintf(w, "blobs     %d referenced, all present and intact, %s\n", v.Blobs, bytesize.Format(v.Bytes))
	default:
		fmt.Fprintf(w, "blobs     %d referenced: %d missing, %d damaged\n", v.Blobs, len(v.Missing), len(v.Damaged))
		writeList(w, "missing ", v.Missing)
		writeList(w, "damaged ", v.Damaged)
	}
	fmt.Fprintln(w, "config    "+carriedText(v.Carried))
}

func writeList(w io.Writer, label string, items []string) {
	for i, item := range items {
		if i == listed {
			fmt.Fprintf(w, "          %sand %d more\n", label, len(items)-listed)
			return
		}
		fmt.Fprintf(clix.TermSafe(w), "          %s%s\n", label, item)
	}
}

func carriedText(c backup.Carried) string {
	vars := "no variables"
	if len(c.Variables) > 0 {
		vars = fmt.Sprintf("the names of %d variables it reads: %s", len(c.Variables), strings.Join(c.Variables, ", "))
	}
	if len(c.Defaults) > 0 {
		vars += fmt.Sprintf("; %d more with a default in the file: %s", len(c.Defaults), strings.Join(c.Defaults, ", "))
	}
	switch {
	case c.Config:
		return "kazari.yaml, and " + vars
	case len(c.Variables)+len(c.Defaults) > 0:
		return "no configuration file, and " + vars
	}
	return "none: taken by an older release, or by a server with neither a configuration file nor KAZARI_* variables"
}
