package seeds

import (
	"errors"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/gorm"
	"k8s.io/utils/pointer"
)

func TeamOpsway(db *gorm.DB) {
	// Team
	t := entities.Team{
		Name: "opsway",
	}
	db.FirstOrCreate(&t)

	// Users
	user := entities.User{
		Email:       "admin@opsway.eu",
		Name:        "Douglas Adams",
		DisplayName: pointer.String("Ford Prefect"),
	}

	_ = user.SetPassword("pass")

	result := db.Where(entities.User{Email: user.Email}).FirstOrCreate(&user)
	if result.Error != nil {
		panic(result.Error)
	}

	var teamUser entities.TeamUser
	if err := db.Where("user_id = ? AND team_id = ?", user.ID, t.ID).First(&teamUser).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			db.Create(&entities.TeamUser{
				UserID: user.ID,
				TeamID: t.ID,
				Role:   entities.TeamRoleOwner,
			})
		}
	} else if teamUser.Role == "" || teamUser.Role != entities.TeamRoleOwner {
		teamUser.Role = entities.TeamRoleOwner
		db.Save(&teamUser)
	}
}
