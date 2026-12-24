package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"time"

	"github.com/theesfeld/tersewire/internal/app"
	"github.com/theesfeld/tersewire/internal/config"
	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/seed"
)

func main() {
	reset := flag.Bool("reset", false, "wipe existing data and reseed from scratch")
	flag.Parse()

	if err := run(*reset); err != nil {
		log.Fatalf("seed: %v", err)
	}
}

func run(reset bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	application, err := app.New(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer closeCancel()
		if closeErr := application.Close(closeCtx); closeErr != nil {
			log.Printf("seed: close warning: %v", closeErr)
		}
	}()

	if reset {
		defaultName := "Tersewire"
		empty := ""
		defaultChars := 256
		regOpen := model.RegistrationOpen
		trustFalse := false
		if _, err := application.Instance.SaveSettings(ctx, model.AdminSettingsPatch{
			InstanceName:     &defaultName,
			PublicURL:        &empty,
			PublicDomain:     &empty,
			MaxPostChars:     &defaultChars,
			RegistrationMode: &regOpen,
			TrustProxy:       &trustFalse,
			AutoTLS:          &trustFalse,
		}); err != nil {
			return fmt.Errorf("reset instance settings cache: %w", err)
		}
	}

	summary, err := seed.Run(ctx, application.SeedDeps(), reset)
	if err != nil {
		return err
	}

	// Promote @ada to internal superadmin role (backend authorization only; zero public badge)
	// and mark initial instance setup as completed.
	ada, err := application.Gizmoduck.GetByHandle(ctx, "ada")
	if err != nil {
		return fmt.Errorf("lookup seeded @ada account: %w", err)
	}
	if err := application.Gizmoduck.SetUserRole(ctx, ada.ID, model.RoleSuperadmin); err != nil {
		return fmt.Errorf("promote @ada to superadmin: %w", err)
	}
	if err := application.Instance.MarkSetupCompleted(ctx); err != nil {
		return fmt.Errorf("mark setup completed: %w", err)
	}

	if summary.Skipped {
		log.Printf("Seed data already present (@ada exists); ensured superadmin role & setup completion. Pass --reset to wipe and reseed.")
		return nil
	}

	log.Printf(
		"Tersewire seed complete: %d users, %d follows, %d posts, %d views flushed (superadmin: @ada / %s)",
		summary.UsersCreated,
		summary.FollowsAdded,
		summary.PostsCreated,
		summary.ViewsFlushed,
		summary.DemoPassword,
	)
	return nil
}
