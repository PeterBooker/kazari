package upload_test

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/upload"
	"github.com/PeterBooker/kazari/internal/wire/wiretest"
)

func TestViews(t *testing.T) {
	created, expires := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		got   any
		want  any
		unset []string
	}{
		{
			name: "Upload",
			got: (&upload.Upload{ID: "up1", Owner: "ana", Bytes: 5, CreatedAt: created, ExpiresAt: expires,
				Files: []upload.StagedFile{{Path: "a.txt", Bytes: 5}}, Archive: &upload.Archive{SHA256: "ab12", Bytes: 5}}).View(1024, 4096),
			want:  upload.View{UploadID: "up1", ExpiresAt: expires, MaxChunkBytes: 1024, MaxTotalBytes: 4096},
			unset: []string{"View.ArchiveURL"},
		},
		{
			name: "Chunk",
			got:  upload.StagedFile{Path: "a.txt", StagingIndex: 1, Bytes: 5, ContentType: "text/plain"}.View(),
			want: upload.ChunkResult{Path: "a.txt", BytesReceived: 5},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, tt.got); diff != "" {
				t.Errorf("%s (-want +got):\n%s", tt.name, diff)
			}
			if diff := cmp.Diff(tt.unset, wiretest.Unset(tt.got)); diff != "" {
				t.Errorf("%s leaves fields unset (-want +got):\n%s", tt.name, diff)
			}
		})
	}
}
