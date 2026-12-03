package envprovider

import (
	"context"
	"errors"
	"net/http"

	"gorm.io/gorm"

	"njudilab/internal/model"
	"njudilab/internal/pkg/crypto"
	"njudilab/internal/pkg/response"
)

// StaticProvider 负责静态模式写保护与静态凭据解密。
type StaticProvider struct {
	db     *gorm.DB
	cipher *crypto.Cipher
}

// NewStaticProvider 构造静态环境提供器。
func NewStaticProvider(db *gorm.DB, cipher *crypto.Cipher) *StaticProvider {
	return &StaticProvider{db: db, cipher: cipher}
}

// GuardWrite 在宿主机切为静态后拒绝所有托管写操作。
func (p *StaticProvider) GuardWrite(ctx context.Context, groupID int64) error {
	var env model.GroupEnvironment
	if err := p.db.WithContext(ctx).Where("group_id = ?", groupID).First(&env).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	var host model.LabHost
	if err := p.db.WithContext(ctx).First(&host, env.HostID).Error; err != nil {
		return err
	}
	if !host.Managed {
		return response.New(response.CodeStaticReadOnly, http.StatusForbidden,
			"宿主机已切换为静态模式，无法执行托管操作")
	}
	return nil
}

// DecryptPassword 解密静态覆盖中的 SSH 密码；密文为空时返回空串。
func (p *StaticProvider) DecryptPassword(override *model.StaticOverride) (string, error) {
	if override == nil || override.SSHPasswordEnc == "" {
		return "", nil
	}
	return p.cipher.Decrypt(override.SSHPasswordEnc)
}
