package config

import "testing"

func TestParseUserDataKinds(t *testing.T) {
	cases := map[string]Kind{
		"":                                  KindEmpty,
		"\n  \n":                            KindEmpty,
		"#cloud-config\nhostname: a\n":      KindCloudConfig,
		"#cloud-config\r\nhostname: a\r\n":  KindCloudConfig,
		"#!/bin/sh\necho hi\n":              KindScript,
		"#include\nhttp://x\n":              KindUnsupported,
		"Content-Type: multipart/mixed\n":   KindUnsupported,
		"## template: jinja\n#cloud-config": KindUnsupported,
		"#cloud-config-archive\n- a\n":      KindUnsupported,
		"hello\n":                           KindUnsupported,
		"\x1f\x8b\x08\x00":                  KindUnsupported,
	}
	for in, want := range cases {
		ud, err := ParseUserData([]byte(in))
		if err != nil || ud.Kind != want {
			t.Errorf("ParseUserData(%q) = %v, %v; want %v", in, ud.Kind, err, want)
		}
	}
	if _, err := ParseUserData([]byte("#cloud-config\n- a list\n")); err == nil {
		t.Error("non-mapping cloud-config accepted")
	}
}

func TestMergeDefaultUserFieldwise(t *testing.T) {
	base, _ := Parse([]byte("system_info: {distro: lunar, default_user: {name: lunar, shell: /bin/bash}}\nssh_pwauth: false\n"))
	over, _ := Parse([]byte("system_info: {default_user: {name: ops}}\nssh_pwauth: true\n"))
	m := Merge(base, over)
	if n, _ := m.String("system_info", "default_user", "name"); n != "ops" {
		t.Errorf("name %q", n)
	}
	if s, _ := m.String("system_info", "default_user", "shell"); s != "/bin/bash" {
		t.Errorf("shell %q lost in merge", s)
	}
	if d, _ := m.String("system_info", "distro"); d != "lunar" {
		t.Errorf("distro %q lost in merge", d)
	}
	if !m.Bool(false, "ssh_pwauth") {
		t.Error("top-level key not replaced")
	}
}

func TestSecrets(t *testing.T) {
	c, _ := Parse([]byte(`
password: top
users: [{name: a, passwd: "$6$x$y"}, {name: b, plain_text_passwd: plain}]
chpasswd: {list: "u1:one\nu2:two", users: [{name: c, password: three}]}
`))
	got := map[string]bool{}
	for _, s := range Secrets(c) {
		got[s] = true
	}
	for _, want := range []string{"top", "$6$x$y", "plain", "one", "two", "three"} {
		if !got[want] {
			t.Errorf("secret %q not found in %v", want, got)
		}
	}
}

func TestAsBoolYAML11(t *testing.T) {
	for in, want := range map[any]bool{"yes": true, "No": false, "on": true, "False": false, true: true, 0: false} {
		if AsBool(in, !want) != want {
			t.Errorf("AsBool(%v) != %v", in, want)
		}
	}
}
