//go:build unit

package handler

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestDedicatedLineUsageUpload(t *testing.T) {
	for _, files := range [][]string{{"usage.csv"}, {"other.xlsx"}, {"a.csv", "b.csv"}, nil} {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		for _, name := range files {
			f, err := w.CreateFormFile("file", name)
			require.NoError(t, err)
			_, err = f.Write([]byte("example"))
			require.NoError(t, err)
		}
		for k, v := range map[string]string{
			"start": "start", "end": "end", "preview_token": "preview", "line_id": "14", "revision": "3", "user_id": "91",
			"upload_id": "mid-upload", "total_bytes": "5368709120", "offset": "4294967296",
		} {
			require.NoError(t, w.WriteField(k, v))
		}
		require.NoError(t, w.Close())
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 17})
		c.Params = gin.Params{{Key: "id", Value: "9"}}
		c.Request = httptest.NewRequest(http.MethodPost, "/users/9/usage/preview?user_id=100", &body)
		c.Request.Header.Set("Content-Type", w.FormDataContentType())
		in, ok := lineUsageUpload(c, true)
		if len(files) != 1 || files[0] != "usage.csv" {
			require.False(t, ok)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			continue
		}
		require.True(t, ok)
		require.EqualValues(t, 17, in.AdminID)
		require.EqualValues(t, 9, in.UserID)
		require.EqualValues(t, 14, in.LineID)
		require.EqualValues(t, 3, in.Revision)
		require.Equal(t, "mid-upload", in.UploadID)
		require.Equal(t, int64(5<<30), in.TotalBytes)
		require.Equal(t, int64(4<<30), in.Offset)
		require.Equal(t, "preview", in.PreviewToken)
		require.Equal(t, "example", string(in.File))
	}
}

func TestDedicatedLineUsageConfirmNeedsOnlyReceipt(t *testing.T) {
	for _, tc := range []struct {
		receipt string
		file    bool
		ok      bool
	}{{"preview", false, true}, {"", false, false}, {"preview", true, false}} {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		require.NoError(t, w.WriteField("line_id", "14"))
		require.NoError(t, w.WriteField("revision", "3"))
		require.NoError(t, w.WriteField("preview_token", tc.receipt))
		if tc.file {
			_, err := w.CreateFormFile("file", "usage.csv")
			require.NoError(t, err)
		}
		require.NoError(t, w.Close())
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 17})
		c.Params = gin.Params{{Key: "id", Value: "9"}}
		c.Request = httptest.NewRequest(http.MethodPost, "/users/9/usage/import", &body)
		c.Request.Header.Set("Content-Type", w.FormDataContentType())
		in, ok := lineUsageUpload(c, false)
		require.Equal(t, tc.ok, ok)
		require.Empty(t, in.File)
		if tc.ok {
			require.Equal(t, tc.receipt, in.PreviewToken)
		} else {
			require.Equal(t, http.StatusBadRequest, rec.Code)
		}
	}
}

func TestDedicatedLineAdminUsageDatesRequiresTarget(t *testing.T) {
	h := &DedicatedLineHandler{}
	router := gin.New()
	router.GET("/users/:id/usage/dates", h.AdminUsageDates)
	for _, path := range []string{
		"/users/0/usage/dates?line_id=2&revision=7",
		"/users/9/usage/dates?line_id=2",
		"/users/9/usage/dates?revision=7",
		"/users/9/usage/dates?line_id=-1&revision=7",
		"/users/9/usage/dates?line_id=2&revision=x",
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusBadRequest, w.Code, path)
	}
}

func TestDedicatedLineUsageRequiresLogin(t *testing.T) {
	h := &DedicatedLineHandler{}
	for _, fn := range []gin.HandlerFunc{h.PreviewUsage, h.ImportUsage, h.UsageBatches, h.UsageRecords, h.UsageImportStatus, h.DiscardUsagePreview} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/?user_id=11", nil)
		fn(c)
		require.Equal(t, http.StatusUnauthorized, w.Code)
	}
}
