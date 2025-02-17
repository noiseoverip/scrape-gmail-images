package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	gmail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
)

const (
	credentialsFile = "credentials.json" // Path to your credentials file
	tokenFile       = "token.json"       // Where the OAuth token is saved
	downloadFolder  = "downloads"        // Folder to save downloaded images
)

// getClient retrieves a token, saves it, and returns the generated client.
func getClient(config *oauth2.Config) *http.Client {
	tok, err := tokenFromFile(tokenFile)
	if err != nil {
		tok = getTokenFromWeb(config)
		saveToken(tokenFile, tok)
	}
	return config.Client(context.Background(), tok)
}

// tokenFromFile retrieves a token from a local file.
func tokenFromFile(file string) (*oauth2.Token, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tok := &oauth2.Token{}
	err = json.NewDecoder(f).Decode(tok)
	return tok, err
}

// getTokenFromWeb requests a token from the web, then returns the retrieved token.
func getTokenFromWeb(config *oauth2.Config) *oauth2.Token {
	// Start a local web server to receive the callback.
	codeCh := make(chan string)
	srv := &http.Server{Addr: ":8080"}

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("code")
		if code != "" {
			fmt.Fprintln(w, "Authorization successful. You can now close this window.")
			codeCh <- code
		} else {
			fmt.Fprintln(w, "No code in the callback.")
		}
	})

	// Run the server in a goroutine.
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("ListenAndServe: %v", err)
		}
	}()

	// Generate the auth URL. (Make sure your OAuth credentials in the Cloud Console
	// have http://localhost:8080 set as an authorized redirect URI.)
	authURL := config.AuthCodeURL("state-token", oauth2.AccessTypeOffline)
	fmt.Printf("Go to the following link in your browser:\n%v\n", authURL)

	// Wait for the code to be returned in the callback.
	code := <-codeCh

	// Shutdown the server once we have the code.
	srv.Shutdown(context.Background())

	tok, err := config.Exchange(context.Background(), code)
	if err != nil {
		log.Fatalf("Unable to retrieve token from web: %v", err)
	}
	return tok
}

// saveToken saves a token to a file.
func saveToken(path string, token *oauth2.Token) {
	fmt.Printf("Saving credential file to: %s\n", path)
	f, err := os.Create(path)
	if err != nil {
		log.Fatalf("Unable to cache OAuth token: %v", err)
	}
	defer f.Close()
	json.NewEncoder(f).Encode(token)
}

// processParts recursively checks message parts for image attachments and saves them.
func processParts(srv *gmail.Service, parts []*gmail.MessagePart, userId, msgId, folder string) {
	for _, part := range parts {
		if part.Filename != "" && strings.HasPrefix(part.MimeType, "image/") {
			if part.Body != nil && part.Body.AttachmentId != "" {
				att, err := srv.Users.Messages.Attachments.Get(userId, msgId, part.Body.AttachmentId).Do()
				if err != nil {
					log.Printf("Unable to retrieve attachment for message %s: %v", msgId, err)
					continue
				}
				data, err := base64.URLEncoding.DecodeString(att.Data)
				if err != nil {
					log.Printf("Unable to decode attachment data for message %s: %v", msgId, err)
					continue
				}
				os.MkdirAll(folder, os.ModePerm)
				filePath := filepath.Join(folder, part.Filename)
				if err := ioutil.WriteFile(filePath, data, 0644); err != nil {
					log.Printf("Error writing file %s: %v", filePath, err)
					continue
				}
				fmt.Printf("Saved image: %s\n", filePath)
			}
		}
		// Recursively process nested parts
		if part.Parts != nil {
			processParts(srv, part.Parts, userId, msgId, folder)
		}
	}
}

// processMessage retrieves a full message and processes its payload for image attachments.
func processMessage(srv *gmail.Service, msgId, folder, userId string) {
	msg, err := srv.Users.Messages.Get(userId, msgId).Format("full").Do()
	if err != nil {
		log.Printf("Unable to get message %s: %v", msgId, err)
		return
	}
	if msg.Payload != nil {
		// Check if top-level payload is an image attachment
		if msg.Payload.Filename != "" && strings.HasPrefix(msg.Payload.MimeType, "image/") {
			if msg.Payload.Body != nil && msg.Payload.Body.AttachmentId != "" {
				att, err := srv.Users.Messages.Attachments.Get(userId, msgId, msg.Payload.Body.AttachmentId).Do()
				if err != nil {
					log.Printf("Unable to get attachment for message %s: %v", msgId, err)
				} else {
					data, err := base64.URLEncoding.DecodeString(att.Data)
					if err != nil {
						log.Printf("Error decoding attachment for message %s: %v", msgId, err)
					} else {
						os.MkdirAll(folder, os.ModePerm)
						filePath := filepath.Join(folder, msg.Payload.Filename)
						if err := ioutil.WriteFile(filePath, data, 0644); err != nil {
							log.Printf("Error writing file %s: %v", filePath, err)
						} else {
							fmt.Printf("Saved image: %s\n", filePath)
						}
					}
				}
			}
		}
		// Process nested parts
		if msg.Payload.Parts != nil {
			processParts(srv, msg.Payload.Parts, userId, msgId, folder)
		}
	}
}

func main() {
	ctx := context.Background()
	creds, err := os.ReadFile(credentialsFile)
	if err != nil {
		log.Fatalf("Unable to read client secret file: %v", err)
	}

	config, err := google.ConfigFromJSON(creds, gmail.GmailReadonlyScope)
	if err != nil {
		log.Fatalf("Unable to parse client secret file to config: %v", err)
	}
	client := getClient(config)

	srv, err := gmail.NewService(ctx, option.WithHTTPClient(client))
	if err != nil {
		log.Fatalf("Unable to retrieve Gmail client: %v", err)
	}

	user := "me"
	// Adjust the query as needed (e.g. emails from your daycare with "picture" in the subject)
	query := `from:noreply@babyconnect.com"`

	// List messages that match the query
	resp, err := srv.Users.Messages.List(user).Q(query).Do()
	if err != nil {
		log.Fatalf("Unable to retrieve messages: %v", err)
	}
	if len(resp.Messages) == 0 {
		fmt.Println("No messages found.")
		return
	}
	fmt.Printf("Found %d messages.\n", len(resp.Messages))
	for _, m := range resp.Messages {
		processMessage(srv, m.Id, downloadFolder, user)
	}
}
