package xapp

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
	"github.com/shopspring/decimal"

	"github.com/daodao97/xgo/utils"
	"github.com/daodao97/xgo/xcode"
	"github.com/daodao97/xgo/xlog"
	"github.com/daodao97/xgo/xtrace"
	"github.com/daodao97/xgo/xutil"
)

type SlogWriter struct {
}

func (w SlogWriter) Write(p []byte) (n int, err error) {
	if strings.Contains(string(p), "[Recovery]") {
		return 0, nil
	}
	xlog.Info("gin log", xlog.String("info", string(p)))
	return len(p), nil
}

type responseBodyWriter struct {
	gin.ResponseWriter
	body *bytes.Buffer
	size int
}

func (r *responseBodyWriter) Write(b []byte) (int, error) {
	r.size += len(b)
	// 仅缓存可日志输出的文本响应，避免 PDF 等二进制内容占内存并污染日志
	if isLoggableResponseContentType(r.Header().Get("Content-Type")) {
		r.body.Write(b)
	}
	return r.ResponseWriter.Write(b)
}

type AppOption func(*AppOptions)

type AppOptions struct {
	PrintReqeustLog bool
}

var defaultAppOptions = &AppOptions{
	PrintReqeustLog: true,
}

func WithPrintReqeustLog(printReqeustLog bool) AppOption {
	return func(options *AppOptions) {
		options.PrintReqeustLog = printReqeustLog
	}
}

func NewGin(opts ...AppOption) *gin.Engine {
	appOptions := defaultAppOptions
	for _, opt := range opts {
		opt(appOptions)
	}

	// 添加 decimal 类型验证支持
	if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
		v.RegisterCustomTypeFunc(func(field reflect.Value) interface{} {
			if value, ok := field.Interface().(decimal.Decimal); ok {
				return value.String()
			}
			return nil
		}, decimal.Decimal{})
	}

	logger := SlogWriter{}
	gin.DefaultWriter = logger
	gin.DefaultErrorWriter = logger
	gin.DebugPrintRouteFunc = func(httpMethod, absolutePath, handlerName string, nuHandlers int) {
		xlog.Debug("route", xlog.String("method", httpMethod), xlog.String("path", absolutePath), xlog.String("handler", handlerName))
	}
	if IsProd() {
		gin.SetMode(gin.ReleaseMode)
	} else if IsTest() {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.DebugMode)
	}
	//gin.DebugPrintFunc = func(format string, values ...interface{}) {}
	if !utils.IsGoRun() {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	// r.Use(gin.Recovery())
	r.Use(xtrace.TraceId())
	r.Use(func(c *gin.Context) {
		if !appOptions.PrintReqeustLog {
			c.Next()
			return
		}

		isStaticFile := isStaticFileRequest(c.Request.URL.Path)
		if isStaticFile {
			c.Next()
			return
		}

		// 开始时间
		start := time.Now()

		// 保存请求体
		var bodyBytes []byte
		if c.Request.Body != nil {
			bodyBytes, _ = io.ReadAll(c.Request.Body)
			c.Request.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))
		}

		// 包装响应写入器
		if c.Writer == nil {
			c.Next()
			return
		}
		w := &responseBodyWriter{
			ResponseWriter: c.Writer,
			body:           &bytes.Buffer{},
		}

		// 仅记录json响应

		c.Writer = w

		// 处理请求
		c.Next()

		// 结束时间
		end := time.Now()
		duration := end.Sub(start).Milliseconds()

		// 根据状态码选择日志级别
		logFunc := xlog.DebugC
		if c.Writer != nil {
			if c.Writer.Status() >= 400 {
				logFunc = xlog.WarnC
			}
			if c.Writer.Status() >= 500 {
				logFunc = xlog.ErrorC
			}
		}

		args := []any{
			slog.String("client_ip", c.ClientIP()),
			slog.String("time", end.Format(time.DateTime)),
			slog.Any("duration", duration),
			slog.String("method", c.Request.Method),
			slog.String("path", c.Request.URL.Path),
		}

		if c.Writer != nil {
			args = append(args, slog.Int("status_code", c.Writer.Status()))
		}

		// 添加请求头信息
		headers := make(map[string]string)
		for k, v := range c.Request.Header {
			if len(v) > 0 {
				headers[k] = v[0]
			}
		}
		args = append(args, xlog.Map("headers", headers))

		// 检查是否为文件上传请求
		contentType := c.GetHeader("Content-Type")
		isMultipart := strings.HasPrefix(contentType, "multipart/form-data")

		// 如果不是文件上传，则记录请求体
		if !isMultipart && len(bodyBytes) > 0 {
			const maxBodyLength = 1024 * 10 // 10KB
			bodyStr := string(bodyBytes)
			// if len(bodyStr) > maxBodyLength {
			// 	bodyStr = bodyStr[:maxBodyLength] + "..."
			// }
			args = append(args, slog.String("body", bodyStr))
		}

		if w != nil {
			responseContentType := w.Header().Get("Content-Type")
			if isLoggableResponseContentType(responseContentType) && w.body != nil && w.body.Len() > 0 {
				args = append(args, slog.String("response", w.body.String()))
			} else if w.size > 0 {
				// PDF / 图片等二进制响应只记录类型和大小，不打印内容
				args = append(args,
					slog.String("response_content_type", responseContentType),
					slog.Int("response_size", w.size),
				)
			}
		}

		if appOptions.PrintReqeustLog {
			logFunc(c, "http request", args...)
		}
	})

	// Recovery 中间件放在最后，这样可以捕获所有中间件和业务逻辑中的 panic
	r.Use(gin.CustomRecovery(func(c *gin.Context, err any) {
		path := c.Request.URL.Path
		query := c.Request.URL.RawQuery

		xlog.ErrorC(c, "panic recovered",
			xlog.Time("time", time.Now()),
			xlog.String("path", path),
			xlog.String("query", query),
			xlog.Any("error", err),
			// 可选：添加堆栈信息
			xlog.String("stack", string(xutil.Stack(3))),
		)

		c.JSON(http.StatusInternalServerError, gin.H{
			"code":    500,
			"message": "internal server error",
		})
	}))

	return r
}

func NewGinHttpServer(addr string, engine func() *gin.Engine, opts ...HTTPServerOption) NewServer {
	return NewHttp(addr, func() http.Handler { return engine() }, opts...)
}

var SuccessCode = 0

func SetSuccessCode(code int) {
	SuccessCode = code
}

var MaxMultipartFormSize int64 = 32 << 20 // 32MB

func SetMaxMultipartFormSize(size int64) {
	MaxMultipartFormSize = size
}

type FileUploadRequest struct {
	Name  string                  `form:"name"`
	File  *multipart.FileHeader   `form:"file"`  // 单文件
	Files []*multipart.FileHeader `form:"files"` // 多文件
}

func HanderFunc[Req any, Resp any](handler func(*gin.Context, Req) (*Resp, error)) func(*gin.Context) {
	return func(c *gin.Context) {
		var req Req
		// 首先设置默认值
		setDefaultValues(&req)

		// 保存请求体
		var bodyBytes []byte
		if c.Request.Body != nil {
			bodyBytes, _ = io.ReadAll(c.Request.Body)
			c.Request.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))
		}

		// 检查是否为文件上传请求
		contentType := c.GetHeader("Content-Type")
		isMultipart := strings.HasPrefix(contentType, "multipart/form-data")

		// 如果是文件上传请求，先处理文件
		if isMultipart {
			if err := c.Request.ParseMultipartForm(MaxMultipartFormSize); err != nil {
				c.JSON(200, gin.H{
					"code":    400,
					"message": "文件上传失败: " + err.Error(),
				})
				return
			}
			// 对于文件上传请求，直接使用 ShouldBind
			if err := c.ShouldBind(&req); err != nil {
				c.JSON(200, gin.H{
					"code":    400,
					"message": translateError(err),
				})
				return
			}
		} else {
			c.ShouldBindUri(&req)
			c.ShouldBindQuery(&req)
			err3 := c.ShouldBind(&req)
			if err3 != nil && !errors.Is(err3, io.EOF) && !errors.Is(err3, io.ErrUnexpectedEOF) {
				c.JSON(200, gin.H{
					"code":    400,
					"message": translateError(err3),
				})
				return
			}
		}

		if validator, ok := any(&req).(Validator); ok {
			if err := validator.Validate(); err != nil {
				c.JSON(200, gin.H{
					"code":    400,
					"message": translateError(err),
				})
				return
			}
		}

		resp, err := handler(c, req)
		if err != nil {
			// 判断错误是否是 xcode.Code 类型
			var codeErr *xcode.Code
			if errors.As(err, &codeErr) {
				httpCode := codeErr.HttpCode
				if httpCode == 0 {
					httpCode = 500 // 如果未设置 HttpCode，默认使用 500
				}
				c.JSON(httpCode, gin.H{
					"code":    codeErr.Code,
					"message": codeErr.Message,
				})
				return
			}
			// 如果不是 xcode.Code 类型，使用默认错误码 500
			c.JSON(500, gin.H{
				"code":    500,
				"message": err.Error(),
			})
			return
		}

		var isSSE bool
		if c.Writer != nil {
			isSSE = c.Writer.Header().Get("Content-Type") == "text/event-stream"
		}
		if isSSE {
			return
		}

		body := gin.H{
			"code":    SuccessCode,
			"message": "success",
		}

		if resp != nil {
			body["data"] = resp
		}

		c.JSON(200, body)
	}
}

type defaultSetter struct {
	fieldIndex int
	setFunc    func(reflect.Value, string)
}

var defaultSettersCache sync.Map // 用于缓存每种类型的默认值设置器

func getDefaultSetters(t reflect.Type) []defaultSetter {
	if setters, ok := defaultSettersCache.Load(t); ok {
		return setters.([]defaultSetter)
	}

	var setters []defaultSetter
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if defaultTag := field.Tag.Get("default"); defaultTag != "" {
			setter := defaultSetter{fieldIndex: i}
			switch field.Type.Kind() {
			case reflect.String:
				setter.setFunc = func(v reflect.Value, tag string) { v.SetString(tag) }
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
				setter.setFunc = func(v reflect.Value, tag string) {
					if intValue, err := strconv.ParseInt(tag, 10, 64); err == nil {
						v.SetInt(intValue)
					}
				}
			case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
				setter.setFunc = func(v reflect.Value, tag string) {
					if uintValue, err := strconv.ParseUint(tag, 10, 64); err == nil {
						v.SetUint(uintValue)
					}
				}
			case reflect.Float32, reflect.Float64:
				setter.setFunc = func(v reflect.Value, tag string) {
					if floatValue, err := strconv.ParseFloat(tag, 64); err == nil {
						v.SetFloat(floatValue)
					}
				}
			case reflect.Bool:
				setter.setFunc = func(v reflect.Value, tag string) {
					if boolValue, err := strconv.ParseBool(tag); err == nil {
						v.SetBool(boolValue)
					}
				}
			}
			setters = append(setters, setter)
		}
	}

	defaultSettersCache.Store(t, setters)
	return setters
}

func setDefaultValues(obj any) {
	v := reflect.ValueOf(obj)
	if v.Kind() != reflect.Ptr {
		return
	}
	v = v.Elem()

	// 检查是否为结构体类型
	if v.Kind() != reflect.Struct {
		return
	}

	t := v.Type()
	setters := getDefaultSetters(t)
	for _, setter := range setters {
		field := v.Field(setter.fieldIndex)
		if field.IsZero() {
			defaultTag := t.Field(setter.fieldIndex).Tag.Get("default")
			setter.setFunc(field, defaultTag)
		}
	}
}

// 判断是否为静态文件请求
func isStaticFileRequest(path string) bool {
	staticFileExtensions := []string{".js", ".css", ".jpg", ".jpeg", ".png", ".gif", ".ico", ".svg", ".woff", ".woff2", ".ttf", ".eot"}
	for _, ext := range staticFileExtensions {
		if strings.HasSuffix(path, ext) {
			return true
		}
	}
	return false
}

// isLoggableResponseContentType 判断响应体是否适合写入访问日志。
// application/pdf、图片、octet-stream 等文件/二进制内容不应打印。
func isLoggableResponseContentType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if i := strings.Index(ct, ";"); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	if ct == "" {
		return true
	}
	if strings.HasPrefix(ct, "text/") {
		return true
	}
	switch ct {
	case "application/json",
		"application/problem+json",
		"application/ld+json",
		"application/xml",
		"application/javascript",
		"application/x-www-form-urlencoded":
		return true
	}
	return strings.HasSuffix(ct, "+json") || strings.HasSuffix(ct, "+xml")
}
