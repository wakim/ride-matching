// Package httpx provides the admin server, the public HTTP middleware and JSON helpers.
//
// A typical main wires the servers and waits for a signal:
//
//	ctx, stop := httpx.SignalContext(context.Background())
//	defer stop()
//	admin := httpx.NewAdmin(cfg.ServiceName, cfg.AdminAddr,
//		httpx.Check{Name: "kafka", Fn: pingKafka})
//	api := &http.Server{
//		Addr:    cfg.HTTPAddr,
//		Handler: httpx.Middleware(cfg.ServiceName, admin.Registerer, mux),
//	}
//	if err := httpx.Run(ctx, admin.Server(), api); err != nil {
//		logger.Error("run", "err", err)
//	}
package httpx
