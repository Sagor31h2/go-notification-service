package main

import (
	"os"

	"notification-service/internal/app"
	"notification-service/internal/config"
)

func main() {
	var cfg config.Common
	if app.Run("worker", &cfg, nil) != nil {
		os.Exit(1)
	}
}
