package textfold_test

import (
	"fmt"
	"strings"

	"github.com/cplieger/go/textfold"
)

func ExampleFold() {
	titles := []string{"Pokémon: The First Movie", "Ocean's Eleven", "君の名は。"}
	for _, typed := range []string{"pokemon", "OCEANS", "君の"} {
		for _, title := range titles {
			if strings.Contains(textfold.Fold(title), textfold.Fold(typed)) {
				fmt.Println(typed, "finds", title)
			}
		}
	}
	// Output:
	// pokemon finds Pokémon: The First Movie
	// OCEANS finds Ocean's Eleven
	// 君の finds 君の名は。
}
