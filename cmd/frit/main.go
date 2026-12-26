package main

import (
	"os"

	"frit-new/internal/app"
)

func main() {
	os.Exit(app.Main(os.Args[1:]))
}
