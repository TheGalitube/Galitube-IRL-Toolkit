// galirl is the server of the Galitube IRL Toolkit.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/config"
	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/server"
)

var version = "dev"

const usage = `Galitube IRL Toolkit

  galirl init       create a configuration with fresh keys
  galirl run        start the server (-init creates a missing configuration first)
  galirl check      check the configuration
  galirl password   change the dashboard password
  galirl key        print a random key
  galirl version

-config FILE selects the configuration. Default: $GALIRL_CONFIG, then
galirl.toml in this folder, then /etc/galirl/galirl.toml.
`

func defaultConfig() string {
	if p := os.Getenv("GALIRL_CONFIG"); p != "" {
		return p
	}
	const local, system = "galirl.toml", "/etc/galirl/galirl.toml"
	if _, err := os.Stat(local); err != nil {
		if _, err := os.Stat(system); !errors.Is(err, os.ErrNotExist) {
			return system
		}
	}
	return local
}

func main() {
	log.SetFlags(log.LstdFlags)
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	fs := flag.NewFlagSet("galirl", flag.ExitOnError)
	path := fs.String("config", defaultConfig(), "configuration `file`")
	create := fs.Bool("init", false, "run: create the configuration if it does not exist")
	_ = fs.Parse(os.Args[2:])

	var err error
	switch os.Args[1] {
	case "init":
		err = initialize(*path)
	case "run":
		if _, serr := os.Stat(*path); *create && errors.Is(serr, os.ErrNotExist) {
			err = initialize(*path)
		}
		if err == nil {
			err = run(*path)
		}
	case "check":
		if _, err = config.Load(*path); err == nil {
			fmt.Println("Everything looks good.")
		}
	case "password":
		var h string
		if h, err = newPassword(""); err == nil {
			if err = config.SetPasswordHash(*path, h); err == nil {
				fmt.Println("Password changed. Please restart galirl.")
			}
		}
	case "key":
		fmt.Println(config.NewKey())
	case "version":
		fmt.Println(version)
	default:
		fmt.Print(usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func initialize(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists and will not be overwritten", path)
	}
	h, err := newPassword(os.Getenv("GALIRL_PASSWORD"))
	if err != nil {
		return err
	}
	if err := config.WriteNew(path, h); err != nil {
		return err
	}
	if v := os.Getenv("GALIRL_PUBLIC_HTTP"); v == "1" || v == "true" {
		c, err := config.Read(path)
		if err != nil {
			return err
		}
		c.Server.PublicHTTP = true
		if err := config.Save(path, c); err != nil {
			return err
		}
	}
	fmt.Println("Created", path)
	return nil
}

// newPassword takes pw, asks for one, or generates one, and returns its hash.
func newPassword(pw string) (string, error) {
	read := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	switch {
	case pw != "":
	case term.IsTerminal(int(os.Stdin.Fd())):
		a, err := read("Dashboard password (at least 10 characters, empty = generate one): ")
		if err != nil {
			return "", err
		}
		if a != "" {
			b, err := read("Once more: ")
			if err != nil {
				return "", err
			}
			if a != b {
				return "", errors.New("the passwords do not match")
			}
		}
		pw = a
	default:
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		pw = strings.TrimRight(line, "\r\n")
	}
	if pw == "" {
		pw = config.NewKey()[:16]
		fmt.Printf("\n  Dashboard password: %s\n  It is shown only this once.\n\n", pw)
	}
	if len(pw) < 10 || len(pw) > 72 {
		return "", errors.New("the password needs 10 to 72 characters")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	return string(h), err
}

func run(path string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("galirl %s", version)
	s := server.New(path)
	return s.Run(ctx, s)
}
