package storage

import "context"

type MockManagement interface {
	ListMocks(context.Context, int64, int, int) ([]MockInfo, error)
	GetMock(context.Context, int64, string) (*Recording, error)
	SetMockExpiry(context.Context, int64, string, *int64) (bool, error)
	DeleteMock(context.Context, int64, string) (bool, error)
}
