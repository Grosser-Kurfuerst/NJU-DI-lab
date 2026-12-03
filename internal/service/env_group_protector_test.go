package service

import (
	"testing"

	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/testutil"
)

func TestEnvGroupProtectorFreezesGroupsWithEnvironment(t *testing.T) {
	db := testutil.NewDB(t)
	host := model.LabHost{
		Name: "host-a", IP: "192.168.0.211", PublicIP: "10.60.254.43",
		DockerPort: 2376, MaxGroups: 13, CPULimitCores: 4, MemoryLimitMB: 4096,
		Managed: true, Enabled: true,
	}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	protector := NewEnvGroupProtector(db)

	for i, status := range []string{model.EnvRunning, model.EnvProvisioning, model.EnvStaticOnly} {
		group := model.LabGroup{GroupNo: i + 1, Name: "组", ExpectedWatermarks: []string{}}
		if err := db.Create(&group).Error; err != nil {
			t.Fatal(err)
		}
		protected, err := protector.IsGroupProtectedTx(db, group.ID)
		if err != nil {
			t.Fatal(err)
		}
		if protected {
			t.Fatalf("%s: 无环境记录的小组不应被保护", status)
		}
		env := model.GroupEnvironment{
			GroupID: group.ID, HostID: host.ID, BasePort: 20020 + i*20, PortConfigVersion: 1,
			Status: status, SSHUser: "root", PortMappings: []model.PortMapping{},
		}
		if err := db.Create(&env).Error; err != nil {
			t.Fatal(err)
		}
		err = db.Transaction(func(tx *gorm.DB) error {
			protected, err := protector.IsGroupProtectedTx(tx, group.ID)
			if err != nil {
				return err
			}
			if !protected {
				t.Fatalf("%s: 有环境记录的小组应被保护", status)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
