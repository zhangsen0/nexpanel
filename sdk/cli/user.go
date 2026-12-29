package cli

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/zhangsen0/nexpanel/internal/auth"
	"github.com/zhangsen0/nexpanel/internal/rbac"
	"github.com/zhangsen0/nexpanel/internal/storage"
)

func runUser(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: nexpanel user create --data-dir DIR --username USER --password PASS --role ROLE")
		return 2
	}
	switch args[0] {
	case "create":
		return runUserCreate(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, "usage: nexpanel user create --data-dir DIR --username USER --password PASS --role ROLE")
		return 0
	default:
		return failf(stderr, "unknown user command %q", args[0])
	}
}

func runUserCreate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("user create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "panel data directory (required)")
	username := fs.String("username", "", "user name (2-64 chars: letters, digits, _ . -)")
	password := fs.String("password", "", "password (at least 8 characters)")
	role := fs.String("role", "", "role: owner, admin, operator, auditor or readonly")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: nexpanel user create --data-dir DIR --username USER --password PASS --role ROLE")
		fs.PrintDefaults()
	}
	positional, code := parseFlags(fs, args, stderr)
	if code >= 0 {
		return code
	}
	if len(positional) != 0 {
		fs.Usage()
		return 2
	}
	if strings.TrimSpace(*dataDir) == "" {
		return failf(stderr, "--data-dir is required")
	}
	if *username == "" {
		return failf(stderr, "--username is required")
	}
	if *password == "" {
		return failf(stderr, "--password is required")
	}
	roleVal := rbac.Role(*role)
	if *role == "" {
		return failf(stderr, "--role is required (owner, admin, operator, auditor or readonly)")
	}
	if !rbac.ValidRole(roleVal) {
		return failf(stderr, "invalid role %q (want owner, admin, operator, auditor or readonly)", *role)
	}
	st, err := storage.Open(*dataDir, storage.Options{})
	if err != nil {
		return failf(stderr, "open data directory: %v", err)
	}
	defer st.Close()
	manager := auth.NewManager(st, auth.Options{})
	rec, err := manager.CreateUser(*username, *password, roleVal)
	if err != nil {
		return failf(stderr, "%v", err)
	}
	fmt.Fprintf(stdout, "created user %s with role %s\n", rec.Username, rec.Role)
	return 0
}
