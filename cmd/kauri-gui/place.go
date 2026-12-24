// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

package main

import (
	"runtime"

	qt "github.com/mappu/miqt/qt6"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/window"
)

// placeForm is where someone fills in where backups are.
type placeForm struct {
	*qt.QWidget
	form *qt.QFormLayout
	kind *qt.QComboBox // a folder or S3

	path, user, password                                 *qt.QLineEdit
	server, bucket, prefix, region, ca, access, theirKey *qt.QLineEdit

	folder, s3 []*qt.QWidget // the fields for each kind
}

// newPlaceForm calls changed whenever something else is filled in.
func newPlaceForm(changed func()) *placeForm {
	p := &placeForm{QWidget: qt.NewQWidget2()}
	p.form = qt.NewQFormLayout(p.QWidget)
	p.form.SetContentsMargins(0, 0, 0, 0)
	p.form.SetFieldGrowthPolicy(qt.QFormLayout__AllNonFixedFieldsGrow)

	p.kind = qt.NewQComboBox2()
	p.kind.AddItem("A folder, such as on a USB disk or file share")
	p.kind.AddItem("S3 storage")
	p.kind.SetAccessibleName("Kind of place")
	p.form.AddRow3("&Kind of place:", p.kind.QWidget)

	add := func(list *[]*qt.QWidget, label string, field *qt.QLineEdit, row *qt.QWidget) {
		field.OnTextChanged(func(string) { changed() })
		l := qt.NewQLabel3(label)
		l.SetBuddy(field.QWidget)
		p.form.AddRow(l.QWidget, row)
		*list = append(*list, row)
	}
	var row *qt.QWidget
	p.path, row = newPathField("Folder", chooseFolder(p.QWidget, "Choose the folder with the backups"))
	add(&p.folder, "F&older:", p.path, row)
	p.user, p.password = newField("User name for the file share"), newSecretField("Password for the file share")
	if runtime.GOOS == "windows" {
		p.user.SetPlaceholderText(`Only for a file share, such as \\nas\backups`)
		add(&p.folder, "&User name:", p.user, p.user.QWidget)
		add(&p.folder, "Pass&word:", p.password, p.password.QWidget)
	}

	p.server, p.bucket, p.prefix, p.region = newField("Server"), newField("Bucket"), newField("Folder in the bucket"), newField("Region")
	p.server.SetPlaceholderText("Such as s3.eu-central-1.amazonaws.com")
	p.prefix.SetPlaceholderText("Can be empty")
	p.region.SetPlaceholderText("Can be empty for most servers")
	add(&p.s3, "&Server:", p.server, p.server.QWidget)
	add(&p.s3, "&Bucket:", p.bucket, p.bucket.QWidget)
	add(&p.s3, "F&older in it:", p.prefix, p.prefix.QWidget)
	add(&p.s3, "Re&gion:", p.region, p.region.QWidget)
	p.access, p.theirKey = newField("Access key"), newSecretField("Secret key")
	add(&p.s3, "&Access key:", p.access, p.access.QWidget)
	add(&p.s3, "Sec&ret key:", p.theirKey, p.theirKey.QWidget)
	p.ca, row = newPathField("Certificate file", chooseFile(p.QWidget, "Choose the server's certificate"))
	p.ca.SetPlaceholderText("Only for a server with its own certificate authority")
	add(&p.s3, "Cer&tificate:", p.ca, row)

	show := func(kind int) {
		for _, w := range p.folder {
			p.form.SetRowVisible2(w, kind == 0)
		}
		for _, w := range p.s3 {
			p.form.SetRowVisible2(w, kind == 1)
		}
	}
	p.kind.OnCurrentIndexChanged(func(kind int) {
		show(kind)
		changed()
	})
	show(0)
	return p
}

// place is what was filled in.
func (p *placeForm) place() window.Place {
	if p.kind.CurrentIndex() == 0 {
		return window.Place{Path: p.path.Text(), SMBUser: p.user.Text(), SMBPassword: p.password.Text()}
	}
	return window.Place{
		S3: &agent.S3Target{
			Endpoint: p.server.Text(), Bucket: p.bucket.Text(), Prefix: p.prefix.Text(), Region: p.region.Text(),
		},
		S3CAFile: p.ca.Text(), S3AccessKey: p.access.Text(), S3SecretKey: p.theirKey.Text(),
	}
}

// set fills in where a kit says that the backups are.
func (p *placeForm) set(place window.Place) {
	p.path.SetText(place.Path)
	if s3 := place.S3; s3 != nil {
		p.server.SetText(s3.Endpoint)
		p.bucket.SetText(s3.Bucket)
		p.prefix.SetText(s3.Prefix)
		p.region.SetText(s3.Region)
		p.kind.SetCurrentIndex(1)
		return
	}
	p.kind.SetCurrentIndex(0)
}
