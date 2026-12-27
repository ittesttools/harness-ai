package main

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// purge elimina per sempre ciò che è stato scartato da almeno --days giorni.
func (c *cli) purge(ctx context.Context, o options) error {
	days, err := o.number("days", 30)
	if err != nil {
		return err
	}
	if days < 0 || days > 3650 {
		return errors.New("i giorni vanno da 0 a 3650")
	}
	// Un disco pieno non deve impedire proprio di liberare spazio.
	if err = c.store.Reclaim(); err != nil {
		fmt.Fprintln(c.diag, "Spazio non ancora recuperato dopo un'eliminazione:", err)
	}
	before := time.Now().AddDate(0, 0, -int(days))
	found, err := c.store.Purgeable(before)
	if err != nil {
		return err
	}
	if len(found.IDs) == 0 {
		fmt.Fprintf(c.diag, "Niente da eliminare: nessun dato scartato da più di %d giorni.\n", days)
		if c.table == "" {
			return c.print(found, nil)
		}
		return nil
	}
	if !o.flag("yes") && !c.ask(ctx, fmt.Sprintf("Eliminare per sempre %d scambi e %d file (%s)? Non si torna indietro; i backup già fatti ne conservano una copia.", found.Exchanges, found.Files, bytesText(found.Bytes))) {
		return errors.New("eliminazione non confermata: usare un terminale oppure --yes")
	}
	done, err := c.store.Purge(before, found.IDs)
	if err != nil || c.table == "" {
		return c.print(done, err)
	}
	fmt.Fprintf(c.out, "Eliminati %d scambi e %d file, liberati %s.\n", done.Exchanges, done.Files, bytesText(done.Bytes))
	return nil
}
