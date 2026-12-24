// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"regexp"
	"runtime"
	"strings"
	"text/template"

	"github.com/j-stuff/kauri/internal/repo"
)

// Kit is a recovery kit: what someone needs to restore without this computer.
type Kit struct {
	Text         string `json:"text"` // has the recovery key in it
	ConfirmGroup int    `json:"confirmGroup"`
	Warning      string `json:"warning,omitempty"` // about a new repository
}

// RecoveryKit returns a repository's recovery kit.
func (a *Agent) RecoveryKit(name string) (Kit, error) {
	r, sec, err := a.repository(name)
	if err != nil {
		return Kit{}, err
	}
	return Kit{Text: kitText(r, sec), ConfirmGroup: r.ConfirmGroup}, nil
}

var kitTemplate = template.Must(template.New("kit").Parse(`KAURI RECOVERY KIT

Print this page or save it somewhere other than this computer.

Anyone with this key and access to the backups can read them. Without the key,
nobody can restore them, not even the makers of Kauri.

Recovery key:   {{.Key}}

Repository:     {{.Name}}
Repository ID:  {{.ID}}
Created:        {{.Created}}
{{- if .S3}}
Location:       S3 storage at {{.Endpoint}}
                bucket {{.Bucket}}{{if .Prefix}}, folder {{.Prefix}}{{end}}

This kit leaves out the S3 access key and secret key. You need those too, or new
ones from your storage provider.
{{- else}}
Location:       {{.Path}}
                (on another computer, the drive or mount point can differ)
{{- if .SMBUser}}

This kit leaves out the password of {{.SMBUser}}, who can log in to that file
share. You need it too, or another login that can read the share.
{{- end}}
{{- end}}


TO RESTORE WITH KAURI

Install Kauri on any computer. The commands need administrator rights: use sudo,
or a prompt opened with "Run as administrator".

1. List the backups. KIT-FILE is this page, saved as a text file.

   kauri restore --kit KIT-FILE{{.Extra}}

2. Restore one of them to a new folder.

   kauri restore --kit KIT-FILE{{.Extra}} BACKUP-ID FOLDER
{{if not .S3}}
If the backups are in another place now, add this to both: --path FOLDER
{{- if .SMBUser}}
On Linux, mount the share first, add --path with its folder there, and leave out
--smb-user.
{{- end}}
{{- else if .HasCA}}
{{.CAFile}} must hold the certificate of your storage server's own authority.
{{- end}}
If this page is only on paper, use "kauri repo connect" and type the key.


TO RESTORE WITHOUT KAURI

Get the free kopia tool from https://kopia.io. Kauri uses Kopia {{.Kopia}};
later versions should work too. Then, in a terminal:

1. Connect. When asked for the password, type the recovery key exactly as
   printed above, with capitals and dashes.
{{if .Login}}   Log in to the file share first. This asks for the password of {{.SMBUser}}:

   {{.Login}}
{{end}}{{if .HasCA}}   {{.CAFile}} must hold the certificate of your storage server's own authority.
{{end}}{{if .S3}}   Put your S3 access key and secret key in place of ACCESS-KEY and SECRET-KEY.
{{else}}   If a command isn't allowed to read the backups, start again from here with
   administrator rights: put sudo in front of each command, or use a prompt
   opened with "Run as administrator".
{{end}}
   {{.Connect}}

2. List the backups. Each has an ID starting with "k".

   kopia snapshot list --all --show-identical

3. Restore one of them to a new folder.

   kopia snapshot restore BACKUP-ID FOLDER
`))

func kitText(r Repository, sec secrets) string {
	quote := func(s string) string { return quoteFor(runtime.GOOS == "windows", s) }
	const caFile = "ca.pem"
	connect := "kopia repository connect filesystem --path=" + quote(r.Target.Path)
	t := r.Target.s3()
	t.Endpoint = strings.TrimSuffix(strings.TrimPrefix(t.Endpoint, "https://"), "/")
	t.Prefix = strings.Trim(t.Prefix, "/")
	if r.Target.S3 != nil {
		connect = "kopia repository connect s3 --endpoint=" + quote(t.Endpoint) + " --bucket=" + quote(t.Bucket)
		if t.Prefix != "" {
			connect += " --prefix=" + quote(t.Prefix+"/")
		}
		if t.Region != "" {
			connect += " --region=" + quote(t.Region)
		}
		if t.RootCA != "" {
			connect += " --root-ca-pem-path=" + caFile
		}
		connect += " --access-key=ACCESS-KEY --secret-access-key=SECRET-KEY"
	}
	login, extra := "", ""
	if t.RootCA != "" {
		extra = " --s3-ca " + caFile
	}
	if sec.SMBUser != "" {
		// Only the share, such as \\nas\backup: the first four parts of the path.
		parts := strings.SplitN(r.Target.Path, `\`, 5)
		share := strings.Join(parts[:min(4, len(parts))], `\`)
		extra = " --smb-user " + quote(sec.SMBUser)
		login = "net use " + quote(share) + " * /user:" + quote(sec.SMBUser)
	}
	var b strings.Builder
	err := kitTemplate.Execute(&b, map[string]any{
		"Key": sec.RecoveryKey, "Name": r.Name, "ID": r.ID,
		"Created": r.Created.Format("2 January 2006"),
		"Path":    r.Target.Path, "S3": r.Target.S3 != nil,
		"Endpoint": t.Endpoint, "Bucket": t.Bucket, "Prefix": t.Prefix,
		"SMBUser": sec.SMBUser, "Login": login,
		"HasCA": t.RootCA != "", "CAFile": caFile,
		"Extra": extra, "Connect": connect, "Kopia": repo.KopiaVersion,
	})
	if err != nil {
		panic(err) // the template is fixed, and a Builder can't fail
	}
	return b.String()
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=-]+$`)

// quoteFor quotes a command-line argument for a POSIX shell, or for both
// PowerShell and the Windows command prompt.
func quoteFor(windows bool, s string) string {
	switch {
	case plainWord.MatchString(s):
		return s
	case windows:
		if strings.HasSuffix(s, `\`) {
			s += `\`
		}
		return `"` + s + `"`
	}
	return `'` + strings.ReplaceAll(s, `'`, `'\''`) + `'`
}
