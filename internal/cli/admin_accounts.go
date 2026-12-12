package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/bytesize"
	"github.com/PeterBooker/kazari/internal/clix"
	"github.com/PeterBooker/kazari/internal/dirlock"
	"github.com/PeterBooker/kazari/internal/preflight"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

// printLink puts the address alone on stdout so it can be piped, and the hand-over
// notes on stderr.
func (r *runner) printLink(v any, l *user.CreatedLink, what string) error {
	return r.Emit(v, func(w io.Writer) error {
		fmt.Fprintln(w, l.URL)
		fmt.Fprintf(clix.TermSafe(r.Stderr), "%s: it works once, until %s; send it over a channel you trust\n", what, clix.FmtTime(l.ExpiresAt))
		return nil
	})
}

type AdminUsersShowCmd struct {
	Handle string `arg:"" help:"The user's handle."`
}

func (c *AdminUsersShowCmd) Run(r *runner, cl clix.AdminAPI) error {
	u, err := cl.GetUser(r.Ctx, c.Handle)
	if err != nil {
		return err
	}
	return r.printUser(u)
}

type AdminUsersInviteCmd struct {
	Handle  string `arg:"" help:"The user's handle."`
	Email   string `help:"Email address; they can sign in with it or with the handle." placeholder:"EMAIL"`
	Name    string `help:"Display name." placeholder:"NAME"`
	Role    string `help:"member (default) or admin." placeholder:"ROLE"`
	Quota   string `help:"Storage quota, such as 500MiB (default: the server's)." placeholder:"SIZE"`
	Replace bool   `help:"Make a new invite link for a user who exists and has not set a password yet; the link before it stops working. A user who has a password gets a reset link instead (admin users reset-password)."`
}

func (c *AdminUsersInviteCmd) Run(r *runner) error {
	if c.Replace {
		if c.Email != "" || c.Name != "" || c.Role != "" || c.Quota != "" {
			return clix.Usagef("admin users invite: --replace makes a link for an existing user and takes no other flag; change the user with admin users update")
		}
		cl, err := r.adminClient(true)
		if err != nil {
			return err
		}
		l, err := cl.IssueLink(r.Ctx, c.Handle, user.LinkBody{Purpose: "invite"})
		if err != nil {
			return err
		}
		return r.printLink(l, l, "new invite link for "+c.Handle)
	}
	req := user.InviteBody{Handle: c.Handle, Email: c.Email, DisplayName: c.Name, Role: c.Role}
	if c.Quota != "" {
		n, err := parseSize(c.Quota)
		if err != nil {
			return clix.Usagef("admin users invite: --quota: %v", err)
		}
		req.QuotaBytes = &n
	}
	cl, err := r.adminClient(true)
	if err != nil {
		return err
	}
	out, err := cl.Invite(r.Ctx, req)
	if err != nil {
		return err
	}
	return r.printLink(out, &out.Link, fmt.Sprintf("invited %s as %s", out.User.Handle, out.User.Role))
}

type AdminUsersResetPasswordCmd struct {
	Handle    string `arg:"" help:"The user's handle."`
	RevokeAll bool   `name:"revoke-all" help:"Using the link also revokes the user's API keys and disconnects their apps."`
}

func (c *AdminUsersResetPasswordCmd) Run(r *runner, cl clix.AdminAPI) error {
	l, err := cl.IssueLink(r.Ctx, c.Handle, user.LinkBody{Purpose: "reset", RevokeAll: c.RevokeAll})
	if err != nil {
		return err
	}
	what := "password reset link for " + c.Handle
	if l.RevokeAll {
		what += ", which also revokes their keys and connected apps"
	}
	return r.printLink(l, l, what)
}

type AdminUsersSignOutCmd struct {
	Handle string `arg:"" help:"The user's handle."`
}

func (c *AdminUsersSignOutCmd) Run(r *runner, cl clix.AdminAPI) error {
	if err := cl.EndSessions(r.Ctx, c.Handle); err != nil {
		return err
	}
	return r.Emit(wire.OK{OK: true}, func(w io.Writer) error {
		fmt.Fprintf(w, "signed %s out of every browser\n", c.Handle)
		return nil
	})
}

type AdminInvitesCmd struct {
	List   AdminInvitesListCmd   `cmd:"" help:"List the invite, reset and setup links that still work."`
	Revoke AdminInvitesRevokeCmd `cmd:"" help:"End a link by its id."`
}

type AdminInvitesListCmd struct{}

func (c *AdminInvitesListCmd) Run(r *runner, cl clix.AdminAPI) error {
	links, err := cl.ListLinks(r.Ctx)
	if err != nil {
		return err
	}
	return r.Emit(links, func(w io.Writer) error {
		tw := clix.NewTable(w)
		tw.Row("ID", "USER", "PURPOSE", "BY", "CREATED", "EXPIRES")
		for _, l := range links {
			purpose := l.Purpose
			if l.RevokeAll {
				purpose += " (revokes keys and apps)"
			}
			tw.Row(l.ID, dash(l.User), purpose, dash(l.CreatedBy), clix.FmtTime(l.CreatedAt), clix.FmtTime(l.ExpiresAt))
		}
		return tw.Flush()
	})
}

type AdminInvitesRevokeCmd struct {
	ID int64 `arg:"" help:"The link's id, from invites list."`
}

func (c *AdminInvitesRevokeCmd) Run(r *runner, cl clix.AdminAPI) error {
	if err := cl.RevokeLink(r.Ctx, c.ID); err != nil {
		return err
	}
	return r.Emit(wire.OK{OK: true}, func(w io.Writer) error {
		fmt.Fprintf(w, "revoked link %d\n", c.ID)
		return nil
	})
}

type AdminSetupLinkCmd struct{}

func (c *AdminSetupLinkCmd) Run(r *runner, cl clix.AdminAPI) error {
	l, err := cl.SetupLink(r.Ctx)
	if err != nil {
		return err
	}
	return r.printLink(l, l, "setup link: whoever opens it becomes the first admin")
}

type AdminBackupCmd struct {
	Dir     string `arg:"" help:"Directory to write into; it must be empty or not exist yet. - writes the archive to standard output as tar."`
	NoCerts bool   `name:"no-certs" help:"Leave out certmagic/, the certificate and its private key, which is included over the admin socket."`
	Update  bool   `help:"Bring a directory that an earlier backup wrote up to date: the server sends only the blobs it lacks."`
}

func (c *AdminBackupCmd) Run(r *runner) error {
	if c.Dir == "-" {
		return c.stream(r)
	}
	if c.Update {
		return c.update(r)
	}
	// Before the server is asked, so an unusable directory costs no database copy.
	if err := emptyDir("admin backup", c.Dir, false, "; --update brings an earlier backup up to date"); err != nil {
		return err
	}
	cl, err := r.adminClient(true)
	if err != nil {
		return err
	}
	// The private key goes to the socket alone; over a URL asking would be refused.
	certs := cl.Local() && !c.NoCerts
	body, err := cl.Backup(r.Ctx, certs, nil)
	if err != nil {
		return err
	}
	defer body.Close()
	if err := backup.Extract(body, c.Dir); err != nil {
		switch {
		case errors.Is(err, backup.ErrNotEmpty):
			return clix.Usagef("admin backup: %s is not empty; name an empty directory or one that does not exist yet", c.Dir)
		case errors.Is(err, backup.ErrUnsafeEntry):
			return fmt.Errorf("admin backup: the server sent an archive this command will not unpack: %w", err)
		}
		return fmt.Errorf("admin backup: the backup is incomplete, remove %s and run it again: %w", c.Dir, err)
	}
	files, size, err := treeStats(c.Dir)
	if err != nil {
		return fmt.Errorf("admin backup: %w", err)
	}
	if !cl.Local() {
		fmt.Fprintln(r.Stderr, noCertsNote)
	}
	if r.g.JSON {
		return r.PrintJSON(c.result(files, size, nil))
	}
	fmt.Fprintf(r.Stdout, "wrote %d files, %s, to %s\n", files, bytesize.Format(size), c.Dir)
	return nil
}

const noCertsNote = "certmagic/ is not included: the certificate's private key leaves the server only over the admin socket; " +
	"an instance restored from this backup asks for a new certificate"

type backupResult struct {
	Dir          string `json:"dir"`
	Files        int    `json:"files"`
	Bytes        int64  `json:"bytes"`
	Certificates bool   `json:"certificates"`
	// Of an update alone.
	Written      *int   `json:"written_files,omitempty"`
	WrittenBytes *int64 `json:"written_bytes,omitempty"`
	Removed      *int   `json:"removed_files,omitempty"`
}

func (c *AdminBackupCmd) result(files int, size int64, sum *backup.UpdateSummary) backupResult {
	// What the directory holds, not what was asked: a server behind a proxy has no
	// certificate.
	_, err := os.Stat(filepath.Join(c.Dir, "certmagic"))
	res := backupResult{Dir: c.Dir, Files: files, Bytes: size, Certificates: err == nil}
	if sum != nil {
		res.Written, res.WrittenBytes, res.Removed = &sum.Written, &sum.Bytes, &sum.Removed
	}
	return res
}

// update sends the names of the blobs the directory holds, so the server answers
// with the rest; a directory with nothing in it gets a whole backup.
func (c *AdminBackupCmd) update(r *runner) error {
	entries, err := os.ReadDir(c.Dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return clix.Usagef("admin backup: %v; name a directory that kazari admin backup wrote", err)
	}
	if len(entries) > 0 {
		if fi, err := os.Stat(filepath.Join(c.Dir, "kazari.db")); err != nil || !fi.Mode().IsRegular() {
			return clix.Usagef("admin backup: %s holds no kazari.db; --update takes a directory that kazari admin backup wrote", c.Dir)
		}
	}
	var held bytes.Buffer
	if err := backup.WriteHeld(&held, c.Dir); err != nil {
		return fmt.Errorf("admin backup: %w", err)
	}
	cl, err := r.adminClient(true)
	if err != nil {
		return err
	}
	body, err := cl.Backup(r.Ctx, cl.Local() && !c.NoCerts, &held)
	if err != nil {
		return err
	}
	defer body.Close()
	sum, err := backup.Update(body, c.Dir)
	if err != nil {
		if errors.Is(err, backup.ErrUnsafeEntry) {
			return fmt.Errorf("admin backup: the server sent an archive this command will not unpack: %w", err)
		}
		return fmt.Errorf("admin backup: the update is incomplete and %s is still the earlier backup; run it again: %w", c.Dir, err)
	}
	files, size, err := treeStats(c.Dir)
	if err != nil {
		return fmt.Errorf("admin backup: %w", err)
	}
	if !cl.Local() {
		fmt.Fprintln(r.Stderr, noCertsNote)
	}
	if r.g.JSON {
		return r.PrintJSON(c.result(files, size, &sum))
	}
	fmt.Fprintf(r.Stdout, "wrote %d files, %s, and removed %d; %s holds %d files, %s\n",
		sum.Written, bytesize.Format(sum.Bytes), sum.Removed, c.Dir, files, bytesize.Format(size))
	return nil
}

// For a backup that leaves a container through docker exec or goes to other storage.
func (c *AdminBackupCmd) stream(r *runner) error {
	if err := r.notTerminal("admin backup -", "kazari-backup.tar"); err != nil {
		return err
	}
	cl, err := r.adminClient(true)
	if err != nil {
		return err
	}
	body, err := cl.Backup(r.Ctx, cl.Local() && !c.NoCerts, nil)
	if err != nil {
		return err
	}
	defer body.Close()
	if _, err := io.Copy(r.Stdout, body); err != nil {
		return fmt.Errorf("admin backup: the archive is incomplete: %w", err)
	}
	if !cl.Local() {
		fmt.Fprintln(r.Stderr, "certmagic/ is not included: the certificate's private key leaves the server only over the admin socket")
	}
	return nil
}

func treeStats(dir string) (files int, size int64, err error) {
	err = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files++
		size += info.Size()
		return nil
	})
	return files, size, err
}

type AdminRestoreBackupCmd struct {
	Backup  string `arg:"" help:"Backup to restore: a directory that kazari admin backup wrote, an archive (.tar) it or the dashboard wrote, - for an archive on standard input, or a database copy from the data directory's pre-migrate folder."`
	DataDir string `name:"data-dir" help:"Data directory to restore into (default: data_dir of the server's configuration on this host, /var/lib/kazari unless it says otherwise)." placeholder:"PATH"`
	Force   bool   `help:"Replace the database, blobs and staged uploads the data directory holds, and its certificates when the backup has some; a database copy replaces only the database and staged uploads."`
}

func (c *AdminRestoreBackupCmd) Run(r *runner) error {
	if err := serverOnly("admin restore-backup"); err != nil {
		return err
	}
	var (
		archive  io.Reader
		database bool
	)
	if c.Backup == "-" {
		if r.terminal() {
			return clix.Usagef("admin restore-backup: standard input is a terminal; redirect an archive to it, such as < kazari-backup.tar")
		}
		archive = r.Stdin
	} else if fi, err := os.Stat(c.Backup); err != nil {
		return clix.Usagef("admin restore-backup: %v; name a directory or an archive that kazari admin backup wrote, or a database copy from pre-migrate", err)
	} else if !fi.IsDir() {
		// Only a regular file is read twice: a pipe would lose what the first read took.
		if fi.Mode().IsRegular() {
			if database, err = backup.IsDatabase(c.Backup); err != nil {
				return fmt.Errorf("admin restore-backup: %w", err)
			}
		}
		if !database {
			f, err := os.Open(c.Backup)
			if err != nil {
				return fmt.Errorf("admin restore-backup: %w", err)
			}
			defer f.Close()
			archive = f
		}
	}
	dataDir := c.DataDir
	if dataDir == "" {
		cfg, err := r.serverConfig()
		if err != nil {
			return clix.Usagef("admin restore-backup: %v; name the data directory with --data-dir", err)
		}
		dataDir = cfg.DataDir
	}
	if !database {
		if _, err := hostStateDir.prepare(r.Ctx, dataDir); err != nil {
			return fmt.Errorf("admin restore-backup: %w", err)
		}
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return fmt.Errorf("admin restore-backup: %w", err)
	}
	lock, err := dirlock.Acquire(dataDir)
	switch _, locked := errors.AsType[*dirlock.LockedError](err); {
	case locked:
		return clix.Usagef("admin restore-backup: %v; stop the server first (sudo systemctl stop kazari, or docker compose stop kazari)", err)
	case errors.Is(err, fs.ErrPermission):
		return clix.Usagef("admin restore-backup: %v; run it as root, for example with sudo", err)
	case err != nil:
		return fmt.Errorf("admin restore-backup: %w", err)
	}
	defer lock.Release()
	opts := backup.RestoreOptions{Replace: c.Force}
	var sum backup.RestoreSummary
	switch {
	case database:
		sum, err = backup.RestoreDatabase(c.Backup, dataDir, opts)
	case archive != nil:
		sum, err = backup.RestoreArchive(r.Ctx, archive, dataDir, opts)
	default:
		sum, err = backup.Restore(c.Backup, dataDir, opts)
	}
	switch {
	case errors.Is(err, backup.ErrNotBackup):
		name := c.Backup
		if name == "-" {
			name = "standard input"
		}
		return clix.Usagef("admin restore-backup: %s holds no kazari.db; name a directory or an archive that kazari admin backup wrote", name)
	case errors.Is(err, backup.ErrNoInstance):
		return clix.Usagef("admin restore-backup: %s holds no instance; a database copy goes back only over the instance it came from, so restore a whole backup", dataDir)
	case errors.Is(err, backup.ErrLiveDatabase):
		return clix.Usagef("admin restore-backup: %s is the database of %s; name a copy from its pre-migrate directory", c.Backup, dataDir)
	case errors.Is(err, context.Canceled):
		return errInterrupted
	case errors.Is(err, backup.ErrNotEmpty):
		return clix.Usagef("admin restore-backup: %s already holds an instance; add --force to replace it with the backup", dataDir)
	case errors.Is(err, fs.ErrPermission):
		return clix.Usagef("admin restore-backup: %v; run it as root, for example with sudo", err)
	case err != nil:
		return err
	}
	if r.g.JSON {
		return r.PrintJSON(struct {
			DataDir string `json:"data_dir"`
			Files   int    `json:"files"`
			Bytes   int64  `json:"bytes"`
			backup.Carried
		}{dataDir, sum.Files, sum.Bytes, sum.Carried})
	}
	if database {
		fmt.Fprintf(r.Stdout, "restored the database, %s, into %s; start the server, then run kazari admin ready\n", bytesize.Format(sum.Bytes), dataDir)
		return nil
	}
	fmt.Fprintf(r.Stdout, "restored %d files, %s, into %s; start the server, then run kazari admin ready\n", sum.Files, bytesize.Format(sum.Bytes), dataDir)
	c.writeCarried(r.Stdout, sum.Carried)
	return nil
}

// writeCarried says where the configuration the backup carries is: a new host
// needs it, and a restore never puts it in place of the one the server reads.
func (c *AdminRestoreBackupCmd) writeCarried(w io.Writer, carried backup.Carried) {
	if carried.Config {
		switch fi, err := os.Stat(c.Backup); {
		case err == nil && fi.IsDir():
			fmt.Fprintf(w, "the backup holds the configuration file it was taken with, %s; on a new host, put it where the server reads its configuration\n",
				filepath.Join(c.Backup, "config", "kazari.yaml"))
		case c.Backup == "-":
			fmt.Fprintln(w, "the backup holds the configuration file it was taken with; on a new host, take it out of the archive with tar -xf ARCHIVE config/kazari.yaml and put it where the server reads its configuration")
		default:
			fmt.Fprintf(w, "the backup holds the configuration file it was taken with; on a new host, take it out with tar -xf %s config/kazari.yaml and put it where the server reads its configuration\n", c.Backup)
		}
	}
	if len(carried.Variables) > 0 {
		fmt.Fprintf(w, "the server read these variables, which the backup names but does not hold: %s; on a new host, set them where it reads its environment, such as kazari.env\n",
			strings.Join(carried.Variables, ", "))
	}
	if len(carried.Defaults) > 0 {
		fmt.Fprintf(w, "these variables have a default in the backup's kazari.yaml, which applies where they are unset: %s; on a new host, set those the old host set\n",
			strings.Join(carried.Defaults, ", "))
	}
}

type AdminReadyCmd struct {
	Fresh bool `help:"Run the checks now; without it the server answers from its last run when that is recent."`
}

func (c *AdminReadyCmd) Run(r *runner, cl clix.AdminAPI) error {
	out, err := preflight.Client{Client: cl.Client}.Ready(r.Ctx, c.Fresh)
	if err != nil {
		return err
	}
	failed := errors.New("readiness checks failed")
	if r.g.JSON {
		if err := r.PrintJSON(out); err != nil {
			return err
		}
		if !out.Ready {
			return failed
		}
		return nil
	}
	findings := make([]preflight.Finding, 0, len(out.Checks))
	for _, ch := range out.Checks {
		findings = append(findings, preflight.Finding{Check: ch.Check, Status: preflight.Status(ch.Status), Detail: ch.Detail})
	}
	preflight.Write(clix.TermSafe(r.Stdout), findings)
	fmt.Fprintf(r.Stdout, "checked %s\n", clix.FmtTime(out.CheckedAt))
	if u := out.Update; u != nil && u.Newer {
		fmt.Fprintf(clix.TermSafe(r.Stdout), "a newer release is available: %s (checked %s)\n", u.Latest, clix.FmtTime(u.CheckedAt))
	}
	if !out.Ready {
		return failed
	}
	return nil
}
