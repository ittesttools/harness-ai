package store

import (
	"regexp"
	"slices"
	"strings"
)

var word = regexp.MustCompile(`[\pL\pN][\pL\pN\pM]*`)

// common sono le parole che compaiono in quasi ogni domanda e non distinguono nulla.
var common = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`
 il lo la i gli le un uno una l d c s n di a da in con su per tra fra
 del dello della dei degli delle dell al allo alla ai agli alle all dal dallo dalla dai dagli dalle dall
 nel nello nella nei negli nelle nell sul sullo sulla sui sugli sulle sull
 e ed o od ma se che chi cui non né anche come dove quando perché perche quale quali quanto quanta quanti quante cosa cos
 è sono sei siamo siete era erano essere stato stata stati state ho hai ha abbiamo avete hanno avere aveva
 mi ti si ci vi ne io tu lui lei noi voi loro mio mia miei mie tuo tua suo sua nostro nostra
 questo questa questi queste quello quella quelli quelle più piu già gia poi può puo devo deve fare fa
 the an of to on for with and or but if is are was were be been do does did have has had it its this that these those
 what which who how when where why can could should would i you he she we they my your our me at by from as not`) {
		m[w] = true
	}
	return m
}()

// Terms estrae al massimo 12 parole utili a cercare. Una domanda fatta solo di
// parole comuni le conserva.
func Terms(text string) []string {
	var useful, all []string
	for _, w := range word.FindAllString(text, 64) {
		w = strings.ToLower(w)
		if len(w) > 120 {
			continue
		}
		if len(all) < 12 && !slices.Contains(all, w) {
			all = append(all, w)
		}
		if len(useful) < 12 && !common[w] && !slices.Contains(useful, w) {
			useful = append(useful, w)
		}
	}
	if len(useful) == 0 {
		return all
	}
	return useful
}
