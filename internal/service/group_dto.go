package service

import "time"

// PublicGroupDTO 是面向学生的脱敏小组视图，绝不含 expected_watermarks。
type PublicGroupDTO struct {
	ID          int64  `json:"id"`
	GroupNo     int    `json:"group_no"`
	Name        string `json:"name"`
	LeaderID    *int64 `json:"leader_id"`
	LeaderName  string `json:"leader_name"`
	MemberCount int    `json:"member_count"`
	MaxMembers  int    `json:"max_members"`
	Locked      bool   `json:"locked"`
}

// MyGroupMemberDTO 是组内成员视图。
type MyGroupMemberDTO struct {
	UserID    int64     `json:"user_id"`
	StudentID string    `json:"student_id"`
	RealName  string    `json:"real_name"`
	Username  string    `json:"username"`
	IsLeader  bool      `json:"is_leader"`
	JoinedAt  time.Time `json:"joined_at"`
}

// MyGroupDTO 是当前学生所属小组视图，绝不含 expected_watermarks。
type MyGroupDTO struct {
	ID           int64              `json:"id"`
	GroupNo      int                `json:"group_no"`
	Name         string             `json:"name"`
	LeaderID     *int64             `json:"leader_id"`
	Locked       bool               `json:"locked"`
	KafkaGroupID string             `json:"kafka_group_id"`
	MaxMembers   int                `json:"max_members"`
	Members      []MyGroupMemberDTO `json:"members"`
}

// AdminGroupDTO 是助教/管理员可见的小组详情（含水印）。
type AdminGroupDTO struct {
	ID                 int64              `json:"id"`
	GroupNo            int                `json:"group_no"`
	Name               string             `json:"name"`
	LeaderID           *int64             `json:"leader_id"`
	LeaderName         string             `json:"leader_name"`
	MemberCount        int                `json:"member_count"`
	MaxMembers         int                `json:"max_members"`
	Locked             bool               `json:"locked"`
	ExpectedWatermarks []string           `json:"expected_watermarks"`
	Members            []MyGroupMemberDTO `json:"members"`
}

// StudentCandidateDTO 是助教编组用的最小学生视图。
type StudentCandidateDTO struct {
	UserID    int64  `json:"user_id"`
	StudentID string `json:"student_id"`
	RealName  string `json:"real_name"`
	GroupID   *int64 `json:"group_id"`
	GroupNo   *int   `json:"group_no"`
}

// AdminGroupListDTO 是全班小组总览及可选候选学生。
type AdminGroupListDTO struct {
	Groups     []AdminGroupDTO       `json:"groups"`
	Candidates []StudentCandidateDTO `json:"candidates,omitempty"`
}

// WatermarkEntry 是批量导入水印的单组数据。
type WatermarkEntry struct {
	GroupNo    int      `json:"group_no"`
	Watermarks []string `json:"watermarks"`
}
