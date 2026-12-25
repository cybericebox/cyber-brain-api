package client

import (
	"strconv"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/cybericebox/cyber-brain-api/chat"
)

// LimitOf says which limit err is a refusal for, and how many are allowed when the server said so, else 0. It is "" for
// any other error. ListChats shows the subject the chats to close.
func LimitOf(err error) (limit chat.Limit, most int) {
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.ResourceExhausted {
		return "", 0
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok {
			most, _ = strconv.Atoi(info.GetMetadata()["limit"])
			return chat.Limit(info.GetReason()), max(most, 0)
		}
	}
	return "", 0
}
