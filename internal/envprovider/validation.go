package envprovider

import (
	"fmt"
	"unicode/utf8"

	"njudilab/internal/model"
	"njudilab/internal/pkg/response"
)

// ValidatePortMappings 校验学生自配端口槽位。
func ValidatePortMappings(basePort int, mappings []model.PortMapping) error {
	if len(mappings) > 17 {
		return response.BadRequest("自定义端口映射不能超过 17 条")
	}
	seen := make(map[int]bool, len(mappings))
	for _, mapping := range mappings {
		if mapping.HostPort < basePort+3 || mapping.HostPort > basePort+19 {
			return response.BadRequest(fmt.Sprintf("宿主机端口 %d 不在本组可用范围 %d..%d", mapping.HostPort, basePort+3, basePort+19))
		}
		if seen[mapping.HostPort] {
			return response.BadRequest(fmt.Sprintf("宿主机端口 %d 重复", mapping.HostPort))
		}
		seen[mapping.HostPort] = true
		if mapping.ContainerPort < 1 || mapping.ContainerPort > 65535 {
			return response.BadRequest("容器端口必须在 1..65535 之间")
		}
		if utf8.RuneCountInString(mapping.Remark) > 64 {
			return response.BadRequest("端口备注不能超过 64 个字符")
		}
	}
	return nil
}
