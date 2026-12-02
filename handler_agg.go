package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/Harry-LamNgo/go_aggregator/internal/database"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

func handlerAgg(s *state, cmd CLICommand) error {

	if len(cmd.Args) != 1 {
		return fmt.Errorf("usage: %v <time between requests>", cmd.Name)
	}

	timeDur := cmd.Args[0]

	timeBetweenReqs, err := time.ParseDuration(timeDur)
	if err != nil {
		return fmt.Errorf("invalid duration - %w", err)
	}

	log.Printf("Collecting feeds every %s...\n", timeBetweenReqs)

	ticker := time.NewTicker(timeBetweenReqs)
	// for init; condition; post ---> Why use this ? --> At the end of this file
	// init omit - condition omit --> does not need initialize and runs infinite loops
	// post: "<-ticker.C" means receive "tick" from ticker channel
	for ; ; <-ticker.C {
		scrapeFeeds(s)
	}

}

func scrapeFeeds(s *state) {
	const maxConcurrency = 5
	// created buffered channel (activeSlots) to prevent overwhelming remote server or database connection pool
	activeSlots := make(chan struct{}, maxConcurrency)

	// Get the next feeds to fetch from the Database
	nextFeeds, err := s.db.GetNextFeedsToFetch(context.Background(), 5)
	if err != nil {
		log.Println("Couldn't get next feeds to fetch", err)
		return
	}

	// Using sync.WaitGroup to check when operation (or fetch data complete)
	var wg sync.WaitGroup

	for _, feed := range nextFeeds {
		wg.Add(1)                 // Register counter of wg before run goroutine (increment 1)
		activeSlots <- struct{}{} // Blocking activeSlots to prevent more data access by sending empty struct

		// About using anonymous function ---> Why use this ? --> At the end of this file
		go func(f database.Feed) {
			defer wg.Done()                  // To signal this goroutine is finish (decrement 1)
			defer func() { <-activeSlots }() // Release activeSlots for new data access
			scrapeFeed(s.db, f)
		}(feed)
	}

	wg.Wait()

}

func scrapeFeed(db *database.Queries, feed database.Feed) {

	// Mark that feed --> update it last time fetched to pushing it to the back of the queue
	// so it won't be picked up again right away.
	err := db.MarkFeedFetched(context.Background(), feed.ID)
	if err != nil {
		log.Printf("Couldn't mark feed %v fetched: %v", feed.Name, err)
		return
	}

	// Fetch latest post (data) from Mark feed URL
	feedData, err := fetchFeed(context.Background(), feed.Url)
	if err != nil {
		log.Printf("Couldn't collect feed %v: %v", feed.Name, err)
		return
	}

	for _, item := range feedData.Channel.Item {

		_, err := db.CreatePost(context.Background(), database.CreatePostParams{
			ID:          uuid.New(),
			CreatedAt:   time.Now().UTC(),
			UpdatedAt:   time.Now().UTC(),
			Title:       item.Title,
			Url:         item.Link,
			Description: nullstr(item.Description),
			PublishedAt: parseRSSDate(item.PubDate),
			FeedID:      feed.ID,
		})
		if err != nil {
			var pqErr *pq.Error
			if errors.As(err, &pqErr) {
				if errors.As(err, &pqErr) && pqErr.Code.Name() == "unique_violation" {
					continue
				}
			}
			log.Printf("Couldn't create post: %v", err)
			continue
		}
	}

	log.Printf("Feed %v collected, %v posts found", feed.Name, len(feedData.Channel.Item))

}

// To use string nullable in postgresql --> using sql.NullString to convert feed string
func nullstr(s string) sql.NullString {
	return sql.NullString{
		String: s,
		Valid:  s != "",
	}
}

// To make String Datetime in feed into TIMESTAMP (NULLABLE) in postgresql
// Using time.Parse with constant time.<layout>
func parseRSSDate(dateStr string) sql.NullTime {
	dateStr = strings.TrimSpace(dateStr)
	if dateStr == "" {
		return sql.NullTime{Valid: false}
	}

	timeFormat := []string{
		time.RFC1123,
		time.RFC1123Z,
		time.RFC3339,
		time.RFC822,
		time.RFC822Z,
	}

	for _, layout := range timeFormat {
		if t, err := time.Parse(layout, dateStr); err == nil {
			return sql.NullTime{
				Time:  t.UTC(),
				Valid: true,
			}
		}
	}
	return sql.NullTime{Valid: false}
}

/*
Why write like this ?
for ; ; <-ticker.C {
	body code
}

Not:
for range ticker.C {
	body code
}
Because this not immediately run body code, it waits for time duration
ticker.C to run the 1st loop of body code

About anonymous function
If I call "go scrapeFeed(s.db, feed)" directly, Go has no built-in way to notify the sync.WaitGroup
Because sync.WaitGroup need to work with wg.Add() and wg.Done()
-> To decrement the counter with wg.Done(), I have to pass &wg into scrapeFeed which is change the signature of this function
-> Change a logic functions is bad practice in Go (and also make it hard to reusable when need)

Solution: By wrapping scrapeFeed in an anonymous function -> it stays clean and reusable

Notice:
if launched an anonymous function without pass var "feed" as argument of anonymous function
In older version Go (before 1.22), the "feed" is reused every iterations
=> Every goroutine would end up reading the last "feed" in slice ("feed" value changes every iteration but it is still the same "feed")

=> as pass "feed" argument -> each "f" is a local copy of "feed" created at the time of calling anonymous function
*/
