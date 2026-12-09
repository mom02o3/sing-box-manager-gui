package gateway

import "errors"

func trustedPath(_ string, _ bool) error {
	return errors.New("网关辅助服务仅支持 Linux")
}
