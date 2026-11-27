//go:build !darwin

package release

import (
	"context"
	"errors"
)

func InstallPublicUpdate(context.Context, Info, PublicUpdate) error {
	return errors.New("此平台暂不支持应用内更新")
}
