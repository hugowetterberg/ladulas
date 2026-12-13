package localapi

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/chat"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// maxChatWait caps how long Read holds a call open waiting for a message.
const maxChatWait = 120 * time.Second

// ChatService implements localv1connect.ChatServiceHandler: a project's chat
// (decision BK).
type ChatService struct {
	chat *chat.Engine
	self string
}

var _ localv1connect.ChatServiceHandler = (*ChatService)(nil)

// NewChatService creates the service; self is this machine's ID.
func NewChatService(engine *chat.Engine, self string) *ChatService {
	return &ChatService{chat: engine, self: self}
}

func roomOf(r *localv1.Room) (chat.Room, error) {
	if r.GetFolderId() == "" || pathsafe.CheckProjectName(r.GetProject()) != nil {
		return chat.Room{}, connect.NewError(connect.CodeInvalidArgument,
			errors.New("a room is a project: its parent folder's ID and its name; "+
				"the folder's own files have none"))
	}

	return chat.Room{FolderID: r.GetFolderId(), Project: r.GetProject()}, nil
}

func (s *ChatService) entry(m chat.Message) *localv1.ChatEntry {
	return &localv1.ChatEntry{
		Id: m.ID, Author: m.Author, AuthorName: m.AuthorName, Mine: m.Author == s.self,
		Body: m.Body, SentAt: timestamppb.New(m.SentAt),
	}
}

// Post implements localv1connect.ChatServiceHandler.
func (s *ChatService) Post(ctx context.Context, req *localv1.PostRequest) (*localv1.PostResponse, error) {
	room, err := roomOf(req.GetRoom())
	if err != nil {
		return nil, err
	}

	msg, members, err := s.chat.Post(ctx, room, req.GetBody())

	switch {
	case errors.Is(err, chat.ErrBody):
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, chat.ErrNotHere):
		return nil, connect.NewError(connect.CodeNotFound, err)
	case err != nil:
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return &localv1.PostResponse{Entry: s.entry(msg), Members: members}, nil
}

// Read implements localv1connect.ChatServiceHandler.
func (s *ChatService) Read(ctx context.Context, req *localv1.ReadRequest) (*localv1.ReadResponse, error) {
	room, err := roomOf(req.GetRoom())
	if err != nil {
		return nil, err
	}

	wait := min(time.Duration(req.GetWait())*time.Second, maxChatWait)

	msgs, err := s.chat.Read(ctx, room, chat.ReadOptions{
		After: req.GetAfter(), Unread: req.GetUnread(), Wait: wait,
		Last: int(req.GetLast()), OthersOnly: req.GetOthersOnly(),
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	res := localv1.ReadResponse{}

	for _, m := range msgs {
		res.Entries = append(res.Entries, s.entry(m))
	}

	return &res, nil
}

// ListRooms implements localv1connect.ChatServiceHandler.
func (s *ChatService) ListRooms(ctx context.Context, _ *localv1.ListRoomsRequest) (*localv1.ListRoomsResponse, error) {
	rooms, err := s.chat.Rooms(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	res := localv1.ListRoomsResponse{}

	for _, r := range rooms {
		res.Rooms = append(res.Rooms, &localv1.RoomSummary{
			Room:     &localv1.Room{FolderId: r.Room.FolderID, Project: r.Room.Project},
			Messages: r.Messages, Unread: r.Unread, Last: timestamppb.New(r.Last),
		})
	}

	return &res, nil
}
