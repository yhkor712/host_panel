package main

// Text 是显示在页面上的一句话，中英文各一份，由页面选择。
// 它也可以当作 error，这时日志里用英文。
type Text struct {
	EN string `json:"en"`
	ZH string `json:"zh"`
}

func (t Text) Error() string { return t.EN }

func (t Text) text() Text { return t }

// because 在后面接上原因。
func (t Text) because(cause error) error { return explained{t, cause} }

type explained struct {
	Text
	cause error
}

func (e explained) Error() string { return e.text().EN }

func (e explained) Unwrap() error { return e.cause }

func (e explained) text() Text {
	cause := textOf(e.cause)
	return Text{e.EN + ": " + cause.EN, e.ZH + "：" + cause.ZH}
}

// textOf 取出错误的中英文。系统给的错误只有一种文字，两边都用它。
func textOf(err error) Text {
	if t, ok := err.(interface{ text() Text }); ok {
		return t.text()
	}
	return Text{err.Error(), err.Error()}
}
