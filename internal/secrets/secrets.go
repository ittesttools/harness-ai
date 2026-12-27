// Package secrets tiene i valori fuori da archivio, configurazione e argomenti.
package secrets

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"syscall"

	"github.com/zalando/go-keyring"
)

var ErrVault = errors.New("operazione sul Portachiavi non riuscita")
var ErrInput = errors.New("nome o valore del segreto non valido")
var valid = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$")

// ValidName dice se il nome è ammesso.
func ValidName(name string) bool { return valid.MatchString(name) }

// Backup è il nome riservato alla password delle copie.
const Backup = "backup-password"

const MaxSize = 2048

type Keychain struct{ service, dir string }

func New(dir string) *Keychain {
	return &Keychain{fmt.Sprintf("harness.%x", sha256.Sum256([]byte(dir))), dir}
}

func (k *Keychain) Set(ctx context.Context, name, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !valid.MatchString(name) || value == "" || len(value) > MaxSize {
		return ErrInput
	}
	if keyring.Set(k.service, name, value) != nil {
		return ErrVault
	}
	return nil
}

var ErrDifferent = errors.New("password diversa già presente nel Portachiavi")

// Keep serializza il controllo e la scrittura fra istanze di harness.
// Solo l'assenza certa della chiave permette di crearla.
func (k *Keychain) Keep(ctx context.Context, name, value string, replace bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !valid.MatchString(name) || value == "" || len(value) > MaxSize {
		return ErrInput
	}
	dir, err := os.Open(k.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	current, err := keyring.Get(k.service, name)
	switch {
	case err == nil && current == value:
		return nil
	case err == nil && !replace:
		return ErrDifferent
	case err != nil && !errors.Is(err, keyring.ErrNotFound):
		return ErrVault
	}
	return k.Set(ctx, name, value)
}

func (k *Keychain) Get(ctx context.Context, name string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !valid.MatchString(name) {
		return "", ErrInput
	}
	value, err := keyring.Get(k.service, name)
	if err != nil {
		return "", ErrVault
	}
	return value, nil
}
func (k *Keychain) Remove(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !valid.MatchString(name) {
		return ErrInput
	}
	if keyring.Delete(k.service, name) != nil {
		return ErrVault
	}
	return nil
}
func (k *Keychain) List(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	names, err := keyring.ListUsers(k.service)
	if err != nil {
		return nil, ErrVault
	}
	slices.Sort(names)
	return append([]string{}, names...), nil
}
