package main

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/apnspush"
	"github.com/Dzarlax-AI/evening-news/go-domain/authority"
	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
)

func runPushLoop(ctx context.Context, service *apnspush.Service, credentials *credentialstore.Store, guard *authority.Guard) {
	// Independent ticks and budgets keep one provider's network latency out of
	// the other provider's critical path. Both drain the same durable queue.
	var workers sync.WaitGroup
	workers.Go(func() { runPushProvider(ctx, service, credentials, guard) })
	workers.Go(func() { runPushProvider(ctx, service.FCMWorker(), credentials, guard) })
	workers.Wait()
}

func runPushProvider(ctx context.Context, service *apnspush.Service, credentials *credentialstore.Store, guard *authority.Guard) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	var sender apnspush.PushSender
	var revision int64
	closeSender := func() {
		if sender != nil {
			sender.CloseIdleConnections()
			sender = nil
		}
	}
	defer closeSender()
	provider := service.Provider()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if guard == nil || guard.Check(ctx) != nil {
				continue
			}
			if service.SenderEnabled(ctx) && credentials != nil {
				raw, meta, err := credentials.Resolve(ctx, provider)
				if err != nil || !meta.Configured || len(raw) == 0 {
					closeSender()
				} else if sender == nil || revision != meta.Revision {
					closeSender()
					revision = meta.Revision
					switch provider {
					case "apns":
						if config, key, e := apnspush.ParseCredential(raw); e == nil {
							sender = &apnspush.Sender{Credential: config, Key: key}
						}
					case "fcm":
						if fcm, e := apnspush.NewFCMSender(raw); e == nil {
							sender = fcm
						}
					}
				}
			} else {
				closeSender()
			}
			if err := service.Process(ctx, sender, 8); err != nil {
				log.Printf("%s delivery pass unavailable", provider)
			}
		}
	}
}
