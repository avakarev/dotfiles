// Command printpath prints each $PATH entry on its own line. An empty entry
// means the current directory, which is usually a mistake, so it is shown
// explicitly.
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

const emptyEntry = ". (empty entry, i.e. the current directory)"

func main() {
	for _, line := range entries(os.Getenv("PATH")) {
		fmt.Println(line)
	}
}

// entries splits a PATH-style list using the OS list separator.
func entries(path string) []string {
	list := filepath.SplitList(path)
	for i, dir := range list {
		if dir == "" {
			list[i] = emptyEntry
		}
	}
	return list
}
