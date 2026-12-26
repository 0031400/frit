package main

import (
	"os"

	"frit/internal/app"
)

func main() {
	os.Exit(app.Main(os.Args[1:]))
}
