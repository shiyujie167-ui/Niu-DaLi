package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// Anyone may call the public test, so it must turn down whatever would reach or
// describe the server's own network, and more tests than the gateway can carry.
func TestVisitorEndpointQualityRefusals(t *testing.T) {
	const visitor = "198.51.100.7"
	original := *system_setting.GetFetchSetting()
	protected := system_setting.FetchSetting{EnableSSRFProtection: true, ApplyIPFilterForDomain: true, AllowedPorts: []string{"443"}}
	unprotected, private, unfiltered := protected, protected, protected
	unprotected.EnableSSRFProtection = false
	private.AllowPrivateIp = true
	unfiltered.ApplyIPFilterForDomain = false
	off := "Public tests are off until the SSRF protection of this site blocks private addresses"

	cases := []struct {
		name    string
		setting system_setting.FetchSetting
		running map[string]int
		body    string
		message string
	}{
		{"the gateway fetches unprotected", unprotected, nil, `{"base_url":"https://1.1.1.1","key":"sk-test"}`, off},
		{"the gateway may fetch private addresses", private, nil, `{"base_url":"https://1.1.1.1","key":"sk-test"}`, off},
		{"the gateway does not check where names lead", unfiltered, nil, `{"base_url":"https://1.1.1.1","key":"sk-test"}`, off},
		{"private address", protected, nil, `{"base_url":"https://10.0.0.8","key":"sk-test"}`, "This address cannot be tested"},
		{"cloud metadata address", protected, nil, `{"base_url":"http://169.254.169.254","key":"sk-test"}`, "This address cannot be tested"},
		{"name of the machine itself", protected, nil, `{"base_url":"https://localhost","key":"sk-test"}`, "This address cannot be tested"},
		{"blocked port", protected, nil, `{"base_url":"https://1.1.1.1:6379","key":"sk-test"}`, "This address cannot be tested"},
		{"not an address", protected, nil, `{"base_url":"file:///etc/passwd","key":"sk-test"}`, "Enter a base URL such as https://api.anthropic.com"},
		{"no key", protected, nil, `{"base_url":"https://1.1.1.1","key":" "}`, "Invalid parameters"},
		{"an official key is ignored, wherever it would go", protected, map[string]int{visitor: maxVisitorTestsPerIP}, `{"base_url":"https://1.1.1.1","key":"sk-test","official_key":"sk-ant","official_base_url":"https://10.0.0.8"}`, "Too many tests are running. Try again in a few minutes"},
		{"the visitor runs enough tests", protected, map[string]int{visitor: maxVisitorTestsPerIP}, `{"base_url":"https://1.1.1.1","key":"sk-test"}`, "Too many tests are running. Try again in a few minutes"},
		{"all visitors run enough tests", protected, map[string]int{"198.51.100.1": maxVisitorTests}, `{"base_url":"https://1.1.1.1","key":"sk-test"}`, "Too many tests are running. Try again in a few minutes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			*system_setting.GetFetchSetting() = tc.setting
			visitorTests.byIP = map[string]int{}
			for ip, count := range tc.running {
				visitorTests.byIP[ip] = count
			}
			t.Cleanup(func() {
				*system_setting.GetFetchSetting() = original
				visitorTests.byIP = map[string]int{}
			})
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/claude-check", strings.NewReader(tc.body))
			c.Request.RemoteAddr = visitor + ":1234"

			TestVisitorEndpointQuality(c)

			var response struct {
				Success bool   `json:"success"`
				Message string `json:"message"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response), recorder.Body.String())
			assert.False(t, response.Success)
			assert.Equal(t, tc.message, response.Message)
		})
	}
}

func TestVisitorTestsEndWithTheRequest(t *testing.T) {
	t.Cleanup(func() { visitorTests.byIP = map[string]int{} })
	visitorTests.byIP = map[string]int{}
	var ends []func()
	for range maxVisitorTestsPerIP {
		end := beginVisitorTest("198.51.100.7")
		require.NotNil(t, end)
		ends = append(ends, end)
	}
	assert.Nil(t, beginVisitorTest("198.51.100.7"))
	assert.NotNil(t, beginVisitorTest("198.51.100.8"), "others are not affected")

	ends[0]()
	assert.NotNil(t, beginVisitorTest("198.51.100.7"))
}

// Every test is kept to calibrate the scoring, without the key it was run with,
// even where the upstream quotes that key back.
func TestQualityTestIsSavedWithoutItsKey(t *testing.T) {
	const key = "sk-visitor-secret-000333"
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.QualityTestRun{}))
	previousDB, original := model.DB, *system_setting.GetFetchSetting()
	model.DB = db
	*system_setting.GetFetchSetting() = system_setting.FetchSetting{EnableSSRFProtection: false}
	t.Cleanup(func() {
		model.DB = previousDB
		*system_setting.GetFetchSetting() = original
	})
	service.InitHttpClient()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key ` + req.Header.Get("X-Api-Key") + `"}}`))
	}))
	t.Cleanup(upstream.Close)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/channel/quality/endpoint", strings.NewReader(`{"base_url":"`+upstream.URL+`","key":"`+key+`","models":["claude-opus-5-5"]}`))
	c.Set("id", 9)

	TestCustomEndpointQuality(c)

	assert.NotContains(t, recorder.Body.String(), key)
	var runs []model.QualityTestRun
	require.NoError(t, db.Find(&runs).Error)
	require.Len(t, runs, 1)
	run := runs[0]
	assert.Equal(t, model.QualityTestSourceEndpoint, run.Source)
	assert.Equal(t, 9, run.UserId)
	assert.Equal(t, upstream.URL+"/v1/messages", run.Endpoint)
	assert.Equal(t, "claude-opus-5-5", run.Model)
	assert.Equal(t, "unreachable", run.Level)
	assert.Positive(t, run.CreatedAt)
	assert.NotContains(t, string(run.Result), key)
	var result struct {
		Plan   []string `json:"plan"`
		Checks []struct {
			ID       string `json:"id"`
			Evidence []any  `json:"evidence"`
		} `json:"checks"`
		Report struct {
			Level string `json:"level"`
		} `json:"report"`
	}
	require.NoError(t, common.UnmarshalJsonStr(string(run.Result), &result))
	assert.Equal(t, "unreachable", result.Report.Level)
	assert.NotEmpty(t, result.Plan)
	require.NotEmpty(t, result.Checks)
	assert.Contains(t, string(run.Result), "invalid x-api-key", "the evidence of the reply is kept")
}
