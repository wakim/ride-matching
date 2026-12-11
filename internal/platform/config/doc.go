// Package config reads the environment variables common to all Go services.
//
// A typical main reads the common block plus its own variables and joins the errors:
//
//	cfg, err := config.Load("ingest")
//	r := config.NewReader()
//	maxBatch := r.Int("INGEST_MAX_BATCH", 5000)
//	if err := errors.Join(err, r.Err()); err != nil {
//		log.Fatal(err)
//	}
package config
