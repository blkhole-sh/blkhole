package services

import (
	"path/filepath"
	"testing"
	"time"

	schema "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
)

func TestQueryLogBufferCannotRestoreDeletedDevicesLogs(t *testing.T) {
	db, err := schema.Open(filepath.Join(t.TempDir(), "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO user(id,name,email,password_hash) VALUES (1,'one','one','hash'),(2,'two','two','hash');
 INSERT INTO device(id,name,os,hash,user_id) VALUES (1,'one','test','device-delete',1),(2,'two','test','user-delete',2),(3,'three','test','keep',1),(4,'four','test','another-user-device',2);
 INSERT INTO query_log (device_hash,domain,timestamp) SELECT hash,'persisted',1 FROM device`)
	if err != nil {
		t.Fatal(err)
	}
	b := NewQueryLogBuffer(repos.NewQueryLogRepo(db))
	for _, hash := range []string{"device-delete", "user-delete", "keep", "another-user-device"} {
		b.Enqueue(hash, "buffered", true)
	}
	if err := repos.NewDeviceRepo(db).Delete(1); err != nil {
		t.Fatal(err)
	}
	if err := repos.NewUserRepo(db).Delete(2); err != nil {
		t.Fatal(err)
	}
	b.Start()
	b.Stop()
	var n, kept int
	if err := db.QueryRow(`SELECT COUNT(*),SUM(device_hash='keep') FROM query_log`).Scan(&n, &kept); err != nil || n != 2 || kept != 2 {
		t.Fatalf("n=%d kept=%d err=%v", n, kept, err)
	}
}

type blockingLogWriter struct {
	repos.QueryLogRepo
	batches chan int
	release chan struct{}
}

func (w *blockingLogWriter) InsertBatch(batch []model.QueryLog) error {
	w.batches <- len(batch)
	<-w.release
	return nil
}

func TestQueryLogBufferDrainsBeforeStopReturns(t *testing.T) {
	writer := &blockingLogWriter{batches: make(chan int), release: make(chan struct{})}
	b := NewQueryLogBuffer(writer)
	// More than one flush, but not enough to fill the channel.
	for i := 0; i < 53; i++ {
		b.Enqueue("dev", "example.test", false)
	}
	b.Start()
	if n := <-writer.batches; n != 50 {
		t.Fatalf("first batch=%d", n)
	}
	stopped := make(chan struct{})
	go func() { b.Stop(); close(stopped) }()
	writer.release <- struct{}{}
	if n := <-writer.batches; n != 3 {
		t.Fatalf("final batch=%d", n)
	}
	select {
	case <-stopped:
		t.Fatal("returned before final write")
	default:
	}
	writer.release <- struct{}{}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
	b.Enqueue("late", "ignored", false)
}
