package dlog

import "log"

const DEBUG = true

func DLog(v ...any) {
	if DEBUG {
		log.Println(v...)
	}
}
