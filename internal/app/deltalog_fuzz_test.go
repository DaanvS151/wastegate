package app

import (
	"testing"
)

// FuzzDeltaLog replays arbitrary commit files the way a table's log is read:
// an error at worst, never a panic.
func FuzzDeltaLog(f *testing.F) {
	f.Add([]byte(`{"commitInfo":{"timestamp":1700000000000,"operation":"WRITE","operationParameters":{"mode":"Append"},"operationMetrics":{"numOutputRows":"10","numFiles":"1"}}}
{"protocol":{"minReaderVersion":3,"minWriterVersion":7,"readerFeatures":["deletionVectors"],"writerFeatures":["deletionVectors"]}}
{"metaData":{"id":"x","format":{"provider":"parquet"},"schemaString":"{\"type\":\"struct\",\"fields\":[{\"name\":\"a\",\"type\":\"long\",\"nullable\":true},{\"name\":\"m\",\"type\":{\"type\":\"map\",\"keyType\":\"string\",\"valueType\":{\"type\":\"array\",\"elementType\":\"integer\",\"containsNull\":true},\"valueContainsNull\":true},\"nullable\":true}]}","partitionColumns":["d"],"configuration":{"delta.deletedFileRetentionDuration":"interval 7 days","delta.logRetentionDuration":"interval 30 days"},"createdTime":1700000000000}}
{"add":{"path":"d=1/part-0.parquet","size":100,"modificationTime":1700000000000,"stats":"{\"numRecords\":10}","deletionVector":{"storageType":"u","pathOrInlineDv":"ab^-aqEH.-t@S}K{vb[*k^","offset":1,"cardinality":2}}}
{"remove":{"path":"d=1/part-old.parquet","deletionTimestamp":1700000000000,"size":50}}
{"sidecar":{"path":"x.parquet"}}
`))
	f.Add([]byte(`{"add":{"path":"%2Fabs%3A","stats":"{\"numRecords\":-1}","deletionVector":{"storageType":"p","pathOrInlineDv":"../../x"}}}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		acts, err := parseDeltaJSON(b)
		if err != nil {
			return
		}
		s := &deltaState{active: map[string]*deltaAdd{}, tomb: map[string]int64{}}
		for _, a := range acts {
			s.apply(a)
			if a.Add != nil {
				a.Add.DeletionVector.file()
				relPath(a.Add.Path)
				tableRel(a.Add.Path, "acct", "c", "t/")
				hiddenPath(a.Add.Path)
			}
			if a.CommitInfo != nil {
				commitInfo(&deltaHistory{}, a.CommitInfo)
			}
		}
		if s.meta != nil {
			deltaSchema(s.meta.SchemaString)
			for _, v := range s.meta.Configuration {
				retentionHours(v, 168)
			}
		}
	})
}
