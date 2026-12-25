package chat_test

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cybericebox/cyber-brain-api/chat"
)

func ExampleEvent_Decode() {
	event := chat.Event{Seq: 7, Type: chat.TypeStep, Data: json.RawMessage(`{"type":"step","key":"build","status":"running","at":1}`)}
	payload, err := event.Decode()
	if err != nil {
		fmt.Println(err)
		return
	}
	switch v := payload.(type) {
	case *chat.Step:
		fmt.Println(v.Key, v.Status)
	case nil:
		fmt.Println("a type this version does not know: ignore it")
	}
	// Output: build running
}

func ExampleError() {
	var err error = &chat.Error{Status: 409, Code: chat.CodeBusy, Message: "the chat is replying"}

	fmt.Println(errors.Is(err, chat.ErrBusy))
	var answer *chat.Error
	if errors.As(err, &answer) {
		fmt.Println(answer.Status, answer.Code)
	}
	// Output:
	// true
	// 409 busy
}
