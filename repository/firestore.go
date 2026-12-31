package repository

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"time"

	"cloud.google.com/go/firestore"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"obliviate/config"
	"obliviate/logs"
	"obliviate/repository/model"
)

const counterShards = 5

type DataBase interface {
	SaveMessage(ctx context.Context, data model.MessageModel) error
	ReadMessage(ctx context.Context, key string, maxReads int) (model.MessageType, error)
	DeleteMessage(context.Context, string) error
	DeleteBeforeNow(context.Context) error
	SaveEncryptedKeys(context.Context, []byte) error
	GetEncryptedKeys(context.Context) ([]byte, error)
	IncreaseCounter(context.Context)
}

type collection struct {
	coll    string
	keyColl string
	keyDoc  string
}

type db struct {
	client            *firestore.Client
	messageCollection collection
	counter           Counter
}

func NewConnection(ctx context.Context, firestoreCredentialFile, projectID, prefix string, prodEnv bool) (*db, error) {
	var opts []option.ClientOption
	if !prodEnv {
		projectID = "" // taken from the credentials file
		opts = append(opts, option.WithAuthCredentialsFile(option.ServiceAccount, firestoreCredentialFile))
	}

	// without a project ID the client takes it from the credentials
	client, err := firestore.NewClient(ctx, cmp.Or(projectID, firestore.DetectProjectID), opts...)
	if err != nil {
		return nil, fmt.Errorf("cannot create firestore client: %v", err)
	}

	d := db{
		messageCollection: collection{coll: prefix + "messages", keyColl: prefix + "commons", keyDoc: "keys"},
		counter:           Counter{counterShards, prefix + "stats", client},
		client:            client,
	}
	slog.InfoContext(ctx, "Firestore connected")

	exists, err := d.counter.counterExists(ctx)
	if err != nil {
		return nil, fmt.Errorf("cannot check the counters: %w", err)
	}
	if !exists {
		if err := d.counter.initCounter(ctx); err != nil {
			return nil, fmt.Errorf("cannot initialize the counters: %v", err)
		}
		slog.InfoContext(ctx, "Counter initialized")
	}

	i, _ := d.counter.getCount(ctx)
	slog.InfoContext(ctx, fmt.Sprintf("Counter = %d", i), logs.Counter, i)

	return &d, nil
}

// SaveMessage stores a new message and never overwrites a stored one. A key is free again once its message is read or
// deleted, so a link holder can still do that first and then save other content; this is an accepted risk.
func (d *db) SaveMessage(ctx context.Context, data model.MessageModel) error {
	_, err := d.client.Collection(d.messageCollection.coll).Doc(data.Key()).Create(ctx, data.Message)
	if status.Code(err) == codes.AlreadyExists {
		return model.ErrMessageExists
	}
	if err != nil {
		return fmt.Errorf("error while saving key: %s, err: %v", data.Key(), err)
	}
	slog.InfoContext(ctx,
		fmt.Sprintf("message saved t: %d, len: %d, c: %s", data.Message.Time, len(data.Message.Txt), data.Message.Country),
		logs.Length, len(data.Message.Txt), logs.Country, data.Message.Country, logs.Time, data.Message.Time, logs.AcceptedLang, ctx.Value(config.AcceptLanguage))
	return nil
}

// ReadMessage reads the message in one transaction and decides from the stored data what happens to it:
// a message without a password (costFactor 0) is deleted, a password-protected one has its read count
// incremented and is deleted once maxReads is reached. The client cannot choose the mode.
func (d *db) ReadMessage(ctx context.Context, key string, maxReads int) (model.MessageType, error) {
	var result model.MessageType

	docRef := d.client.Collection(d.messageCollection.coll).Doc(key)

	err := d.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		// the transaction may be retried, so the result of a previous attempt is discarded
		result = model.MessageType{}

		doc, err := tx.Get(docRef)
		if err != nil {
			if status.Code(err) == codes.NotFound {
				slog.InfoContext(ctx, "message not found")
				return nil
			}
			return fmt.Errorf("error while getting message in transaction, err: %v", err)
		}

		if err := doc.DataTo(&result); err != nil {
			return fmt.Errorf("error mapping data into message struct: %v", err)
		}

		switch {
		case result.ValidTo.Before(time.Now()):
			slog.WarnContext(ctx, "message found but expired")
			result = model.MessageType{}
			return tx.Delete(docRef)
		case result.CostFactor == 0:
			// no password: read once
			return tx.Delete(docRef)
		case result.ReadCount >= maxReads:
			slog.WarnContext(ctx, "message read limit exceeded, deleting", logs.Key, key, "readCount", result.ReadCount)
			result = model.MessageType{}
			return tx.Delete(docRef)
		default:
			slog.InfoContext(ctx, "message read count incremented", logs.Key, key, "readCount", result.ReadCount+1)
			return tx.Update(docRef, []firestore.Update{{Path: "readCount", Value: result.ReadCount + 1}})
		}
	})

	if err != nil {
		return model.MessageType{}, fmt.Errorf("read message transaction error: %v", err)
	}

	return result, nil
}

func (d *db) DeleteMessage(ctx context.Context, key string) error {
	_, err := d.client.Collection(d.messageCollection.coll).Doc(key).Delete(ctx)
	if err != nil {
		return fmt.Errorf("error while deleting key: %s, err: %w", key, err)
	}
	return nil
}

// DeleteBeforeNow deletes the expired messages. A failure does not stop the others from being deleted; it is reported
// in the returned error, and the next call tries the remaining messages again.
func (d *db) DeleteBeforeNow(ctx context.Context) error {
	// https://firebase.google.com/docs/firestore/manage-data/delete-data#go
	iter := d.client.Collection(d.messageCollection.coll).Where("valid", "<", time.Now()).Documents(ctx)
	defer iter.Stop()
	bulkWriter := d.client.BulkWriter(ctx)

	var jobs []*firestore.BulkWriterJob
	var errs []error
	for {
		doc, err := iter.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to iterate: %w", err))
			break
		}
		job, err := bulkWriter.Delete(doc.Ref)
		if err != nil {
			errs = append(errs, fmt.Errorf("cannot queue the deletion: %w", err))
			continue
		}
		jobs = append(jobs, job)
	}
	bulkWriter.End()

	// the writer reports the outcome of each deletion only in its job
	numDeleted := 0
	for _, job := range jobs {
		if _, err := job.Results(); err != nil {
			errs = append(errs, fmt.Errorf("cannot delete: %w", err))
			continue
		}
		numDeleted++
	}

	if numDeleted == 0 && len(errs) == 0 {
		slog.WarnContext(ctx, "Nothing to delete")
		return nil
	}
	slog.InfoContext(ctx, fmt.Sprintf("Deleted %d documents", numDeleted), logs.NumDeleted, numDeleted)
	if len(errs) > 0 {
		// only the first error, because an outage gives the same one for every message
		return fmt.Errorf("%d errors while deleting expired messages, first: %w", len(errs), errs[0])
	}
	return nil
}

// -----------------------------------------------------------

func (d *db) SaveEncryptedKeys(ctx context.Context, encrypted []byte) error {
	keys := model.Key{Key: encrypted}
	_, err := d.client.Collection(d.messageCollection.keyColl).Doc(d.messageCollection.keyDoc).Set(ctx, keys)
	if err != nil {
		return fmt.Errorf("error while saving encrypted keys: %s, err: %v", keys.Key, err)
	}
	slog.InfoContext(ctx, "encrypted keys saved")
	return nil
}

func (d *db) GetEncryptedKeys(ctx context.Context) ([]byte, error) {
	doc, err := d.client.Collection(d.messageCollection.keyColl).Doc(d.messageCollection.keyDoc).Get(ctx)
	if err != nil {
		if status.Code(err) != codes.NotFound {
			return nil, fmt.Errorf("error while getting encrypted keys: %v", err)
		}
		return nil, nil
	}
	key := model.Key{}
	if err := doc.DataTo(&key); err != nil {
		return nil, fmt.Errorf("error mapping data into key struct: %v\n", err)
	}
	slog.DebugContext(ctx, "encrypted keys fetched from db")
	return key.Key, nil
}

func (d *db) IncreaseCounter(ctx context.Context) {
	_, err := d.counter.incrementCounter(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Increase counter error", logs.Error, err)
	}
}
