package main

import (
	"os"

	"github.com/Sagor31h2/go-notification-service/internal/app"
	"github.com/Sagor31h2/go-notification-service/internal/config"
)

func main() {
	var cfg config.Common
	if app.Run("consumer", &cfg, nil) != nil {
		os.Exit(1)
	}
}
