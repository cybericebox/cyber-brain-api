// Package braintest is a fake Cyber Brain for tests: the controller and the chats on loopback, with a certificate
// authority of its own, speaking the real protocol. It thinks and builds nothing: the test says what a chat emits.
//
//	brain := braintest.Start(t) // stops with the test
//	credentials, err := client.Enroll(ctx, client.EnrollConfig{
//		ControllerAddress: brain.ControllerAddress, CAPEM: brain.CAPEM, Token: brain.Token,
//	})
//
// [Brain.Emit] and [Brain.SetArchive] play the chat, [Brain.Chat] shows what it was told. [Brain.Sleep], [Brain.Move],
// [Brain.DropStreams], [Brain.CutArchive], [Brain.FailController], [Brain.FailChat] and [Brain.RefuseByLimit] play what
// goes wrong.
package braintest
