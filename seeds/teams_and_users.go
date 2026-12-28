package seeds

import (
	"github.com/brianvoe/gofakeit"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/pkg/hubsdk"
	"gorm.io/gorm"
	"k8s.io/utils/pointer"
)

func TeamsAndUsers(db *gorm.DB) {
	// Teams
	t := entities.Team{
		Name:                "opsway",
		WeeklyReportEnabled: pointer.Bool(true),
		LogRedactPII:        pointer.Bool(true),
	}
	db.FirstOrCreate(&t)

	// // Monitors
	// for i := 0; i < 30; i++ {
	// 	m := &entities.Monitor{
	// 		Name: gofakeit.Word(),
	// 		Settings: entities.MonitorSettings{
	// 			Method:    "GET",
	// 			URL:       gofakeit.URL(),
	// 			Frequency: time.Minute,
	// 		},
	// 		TeamID: t.ID,
	// 	}
	// 	db.Create(m)
	// }

	// Users
	defaultUsers := []entities.User{
		{
			Name:            "Douglas Adams",
			DisplayName:     pointer.String("I Am Admin"),
			Email:           "admin@opsway.eu",
			IsPlatformOwner: true,
		},
		{
			Name:        "John Doe",
			DisplayName: pointer.String("John"),
			Email:       "john@opsway.eu",
		},
		{
			Name:        "Jane Doe",
			DisplayName: pointer.String("Jane"),
			Email:       "jane@opsway.eu",
		},
	}

	for i := range defaultUsers {
		u := defaultUsers[i]

		_ = u.SetPassword("pass")
		db.Where(entities.User{Email: u.Email}).FirstOrCreate(&u)

		db.Where(entities.TeamUser{UserID: u.ID, TeamID: t.ID}).FirstOrCreate(&entities.TeamUser{
			UserID: u.ID,
			TeamID: t.ID,
			Role:   entities.TeamRoleOwner,
		})
	}

	// Random users

	for i := 0; i < 30; i++ {
		u := entities.User{
			Name:        gofakeit.Name(),
			DisplayName: pointer.String(gofakeit.Username()),
			Email:       gofakeit.Email(),
		}

		_ = u.SetPassword("pass")
		db.Create(&u)

		db.Create(&entities.TeamUser{
			UserID: u.ID,
			TeamID: t.ID,
			Role:   entities.TeamRoleMember,
		})
	}

	// Default Umbrella Platform Entitlements for default team
	for _, p := range hubsdk.Products {
		prod := entities.ProductSlug(p.Slug)
		var ent entities.TeamEntitlement
		db.Where(entities.TeamEntitlement{TeamID: t.ID, Product: prod}).FirstOrCreate(&ent, entities.TeamEntitlement{
			TeamID:       t.ID,
			Product:      prod,
			Tier:         entities.EntitlementTierFree,
			Enabled:      true,
			MonthlyQuota: entities.DefaultMonthlyQuota(prod, entities.EntitlementTierFree),
		})
	}
}
