// Package chat holds what both ends of a chat with Cyber Brain share: the events and their payloads, the errors, the limits,
// and the paths and headers of the HTTP API (api/chat.openapi.yaml).
//
// A program that uses package client needs it for two things: [Event.Decode] turns an event into its payload, and the Err
// variables tell failures apart with errors.Is. The rest is for servers and for clients in other shapes.
package chat
