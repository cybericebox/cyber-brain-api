// Package client is the Go client of Cyber Brain. It speaks both parts of the protocol with one client certificate: the
// controller over gRPC (certificates, opening, waking and closing chats) and each chat over HTTP and server-sent events.
//
// The way from nothing to a finished module:
//
//  1. [Enroll] exchanges a one-time token for [Credentials]. Store them as a secret.
//  2. [New] makes a [Client] of them. When [Credentials.RenewDue], call [Client.Renew], store the answer and make a new
//     client.
//  3. [Client.OpenChat] starts a [Chat]. Store its [Chat.Ref]; [Client.Chat] makes a chat of it again.
//  4. [Chat.Send] says what the module should be, [Chat.Events] gives everything the chat answers.
//  5. On the status "ready" [Chat.Start] starts the build; after the archive event [Chat.Archive] downloads the module.
//
// A chat that is quiet falls asleep. Calls that change something wake it by themselves; reading events does not, so call
// [Chat.Wake] when somebody opens the chat.
//
// A Client and a Chat are safe for concurrent use. Every call ends when its context does, and is repeated with backoff
// when repeating can help. Failures are told apart with errors.Is and the sentinels of package chat; a refusal by a limit
// is read with [LimitOf].
package client
