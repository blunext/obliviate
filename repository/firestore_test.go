package repository

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"

	"cloud.google.com/go/firestore"
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const testCollection = "projects/test/databases/(default)/documents/messages/"

// fakeFirestore answers only the calls used by the tests.
type fakeFirestore struct {
	pb.UnimplementedFirestoreServer
	expired   []string // ids returned by the query
	queryErr  error    // returned after the expired ids
	failing   string   // id whose bulk deletion is refused
	commitErr error    // returned for a single deletion
	deleted   []string // ids of deleted messages
	read      []string // full names of documents read by name
	missing   bool     // documents read by name do not exist
	readErr   error    // returned when documents are read by name
	written   []string // full names of created or updated documents
}

func (f *fakeFirestore) RunQuery(_ *pb.RunQueryRequest, stream pb.Firestore_RunQueryServer) error {
	for _, id := range f.expired {
		now := timestamppb.Now()
		err := stream.Send(&pb.RunQueryResponse{
			ReadTime: now,
			Document: &pb.Document{Name: testCollection + id, CreateTime: now, UpdateTime: now},
		})
		if err != nil {
			return err
		}
	}
	return f.queryErr
}

func (f *fakeFirestore) BatchWrite(_ context.Context, req *pb.BatchWriteRequest) (*pb.BatchWriteResponse, error) {
	resp := &pb.BatchWriteResponse{}
	for _, w := range req.Writes {
		id := strings.TrimPrefix(w.GetDelete(), testCollection)
		st := status.New(codes.OK, "")
		if id == f.failing {
			st = status.New(codes.PermissionDenied, "refused")
		} else {
			f.deleted = append(f.deleted, id)
		}
		resp.Status = append(resp.Status, st.Proto())
		resp.WriteResults = append(resp.WriteResults, &pb.WriteResult{UpdateTime: timestamppb.Now()})
	}
	return resp, nil
}

func (f *fakeFirestore) Commit(_ context.Context, req *pb.CommitRequest) (*pb.CommitResponse, error) {
	if f.commitErr != nil {
		return nil, f.commitErr
	}
	resp := &pb.CommitResponse{CommitTime: timestamppb.Now()}
	for _, w := range req.Writes {
		if doc := w.GetUpdate(); doc != nil {
			f.written = append(f.written, doc.Name)
		} else {
			f.deleted = append(f.deleted, strings.TrimPrefix(w.GetDelete(), testCollection))
		}
		resp.WriteResults = append(resp.WriteResults, &pb.WriteResult{UpdateTime: timestamppb.Now()})
	}
	return resp, nil
}

// BatchGetDocuments reports every document as existing, unless missing or readErr is set.
func (f *fakeFirestore) BatchGetDocuments(req *pb.BatchGetDocumentsRequest, stream pb.Firestore_BatchGetDocumentsServer) error {
	if f.readErr != nil {
		return f.readErr
	}
	for _, name := range req.Documents {
		f.read = append(f.read, name)
		now := timestamppb.Now()
		resp := &pb.BatchGetDocumentsResponse{ReadTime: now}
		if f.missing {
			resp.Result = &pb.BatchGetDocumentsResponse_Missing{Missing: name}
		} else {
			resp.Result = &pb.BatchGetDocumentsResponse_Found{
				Found: &pb.Document{Name: name, CreateTime: now, UpdateTime: now},
			}
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
	return nil
}

// startFake serves fake on a local port and returns its address.
func startFake(t *testing.T, fake *fakeFirestore) string {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	pb.RegisterFirestoreServer(srv, fake)
	go srv.Serve(lis) //nolint:errcheck
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func newTestDB(t *testing.T, fake *fakeFirestore) *db {
	t.Helper()

	client, err := firestore.NewClient(t.Context(), "test",
		option.WithEndpoint(startFake(t, fake)),
		option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())))
	require.NoError(t, err)
	t.Cleanup(func() { client.Close() }) //nolint:errcheck

	return &db{client: client, messageCollection: collection{coll: "messages"}}
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

func TestNewConnection(t *testing.T) {
	fake := &fakeFirestore{}
	t.Setenv("FIRESTORE_EMULATOR_HOST", startFake(t, fake))

	conn, err := NewConnection(t.Context(), "", "my-project", "test_", true)
	require.NoError(t, err)
	t.Cleanup(func() { conn.client.Close() }) //nolint:errcheck

	require.NotEmpty(t, fake.read)
	assert.True(t, strings.HasPrefix(fake.read[0], "projects/my-project/databases/(default)/documents/test_stats/"), fake.read[0])
	assert.Empty(t, fake.written, "an existing counter must not be reset")
}

func TestNewConnection_CreatesMissingCounter(t *testing.T) {
	fake := &fakeFirestore{missing: true}
	t.Setenv("FIRESTORE_EMULATOR_HOST", startFake(t, fake))

	conn, err := NewConnection(t.Context(), "", "my-project", "test_", true)
	require.NoError(t, err)
	t.Cleanup(func() { conn.client.Close() }) //nolint:errcheck

	assert.Len(t, fake.written, counterShards)
}

func TestNewConnection_ReadErrorKeepsCounter(t *testing.T) {
	fake := &fakeFirestore{readErr: status.Error(codes.PermissionDenied, "refused")}
	t.Setenv("FIRESTORE_EMULATOR_HOST", startFake(t, fake))

	_, err := NewConnection(t.Context(), "", "my-project", "test_", true)

	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Empty(t, fake.written, "the counter must not be reset")
}

func TestDeleteMessage(t *testing.T) {
	fake := &fakeFirestore{}
	require.NoError(t, newTestDB(t, fake).DeleteMessage(t.Context(), "a"))
	assert.Equal(t, []string{"a"}, fake.deleted)
}

func TestDeleteMessage_Error(t *testing.T) {
	fake := &fakeFirestore{commitErr: status.Error(codes.PermissionDenied, "refused")}
	err := newTestDB(t, fake).DeleteMessage(t.Context(), "a")
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestDeleteBeforeNow(t *testing.T) {
	tests := []struct {
		name        string
		fake        *fakeFirestore
		wantDeleted []string
		wantLog     string
		wantCode    codes.Code
	}{
		{
			name:    "nothing expired",
			fake:    &fakeFirestore{},
			wantLog: "Nothing to delete",
		},
		{
			name:        "all deleted",
			fake:        &fakeFirestore{expired: []string{"a", "b", "c"}},
			wantDeleted: []string{"a", "b", "c"},
			wantLog:     "Deleted 3 documents",
		},
		{
			name:        "one deletion fails",
			fake:        &fakeFirestore{expired: []string{"a", "b", "c"}, failing: "b"},
			wantDeleted: []string{"a", "c"},
			wantLog:     "Deleted 2 documents",
			wantCode:    codes.PermissionDenied,
		},
		{
			name:        "query breaks after the first message",
			fake:        &fakeFirestore{expired: []string{"a"}, queryErr: status.Error(codes.PermissionDenied, "refused")},
			wantDeleted: []string{"a"},
			wantLog:     "Deleted 1 documents",
			wantCode:    codes.PermissionDenied,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testDB := newTestDB(t, tt.fake)
			logged := captureLogs(t)

			err := testDB.DeleteBeforeNow(t.Context())

			assert.Equal(t, tt.wantCode, status.Code(err))
			assert.ElementsMatch(t, tt.wantDeleted, tt.fake.deleted)
			assert.Contains(t, logged.String(), tt.wantLog)
		})
	}
}
