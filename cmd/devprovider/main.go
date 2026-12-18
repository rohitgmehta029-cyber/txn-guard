// Command devprovider pretends to be the payment provider: it sends a signed
// charge webhook to the server so you can try the flow locally.
//
//	go run ./cmd/devprovider -intent pi_123 -outcome succeeded
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/rohitgmehta029-cyber/go-payments-service/internal/signature"
)

func main() {
	url := flag.String("url", "http://localhost:8080/webhooks/provider", "webhook endpoint")
	secret := flag.String("secret", "whsec_dev_provider", "provider webhook secret")
	intent := flag.String("intent", "", "payment intent ID (required)")
	outcome := flag.String("outcome", "succeeded", "succeeded or failed")
	eventID := flag.String("event-id", "", "event ID; reuse one to see duplicate handling")
	flag.Parse()

	if *intent == "" || (*outcome != "succeeded" && *outcome != "failed") {
		flag.Usage()
		os.Exit(2)
	}
	if *eventID == "" {
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		*eventID = "evt_prov_" + hex.EncodeToString(b)
	}

	data := map[string]string{"payment_intent_id": *intent}
	if *outcome == "failed" {
		data["failure_reason"] = "card_declined"
	}
	body, _ := json.Marshal(map[string]any{"id": *eventID, "type": "charge." + *outcome, "data": data})

	req, _ := http.NewRequest(http.MethodPost, *url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(signature.HeaderName, signature.Header([]byte(*secret), time.Now(), body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	fmt.Printf("event %s -> %d %s", *eventID, resp.StatusCode, out)
}
