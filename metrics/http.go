// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package metrics

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

func Method(m string) string {
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return m
	}
	return "UNKNOWN"
}

func outcomeClass(status int) string {
	switch {
	case status >= 100 && status < 200:
		return "INFORMATIONAL"
	case status >= 200 && status < 300:
		return "SUCCESS"
	case status >= 300 && status < 400:
		return "REDIRECTION"
	case status >= 400 && status < 500:
		return "CLIENT_ERROR"
	case status >= 500 && status < 600:
		return "SERVER_ERROR"
	}
	return "UNKNOWN"
}

func ObserveHTTP(method, uri string, status int, d time.Duration) {
	httpRequests.WithLabelValues(Method(method), uri, strconv.Itoa(status), outcomeClass(status)).Observe(d.Seconds())
}

func RecordUnexpected(api, call string, v any) {
	unexpected.WithLabelValues(api, call, exceptionName(v)).Inc()
}

func exceptionName(v any) string {
	if err, ok := v.(error); ok {
		v = innermost(err)
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", v), "*")
}

func innermost(err error) error {
	for {
		var next error
		switch u := err.(type) {
		case interface{ Unwrap() error }:
			next = u.Unwrap()
		case interface{ Unwrap() []error }:
			if errs := u.Unwrap(); len(errs) > 0 {
				next = errs[0]
			}
		}
		if next == nil {
			return err
		}
		err = next
	}
}

var operationCalls sync.Map

func SetOperationCall(operationID, call string) {
	operationCalls.Store(operationID, call)
}

func CallForOperation(operationID string) string {
	if c, ok := operationCalls.Load(operationID); ok {
		return c.(string)
	}
	return "UNKNOWN"
}
