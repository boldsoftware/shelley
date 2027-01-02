package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

func TestCreateBtwReaderConversationIsAtomicAndStoresPointer(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()
	parent, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.CreateMessage(ctx, CreateMessageParams{
		ConversationID: parent.ConversationID, Type: MessageTypeUser,
		LLMData: llm.UserStringMessage("frozen"),
	})
	if err != nil {
		t.Fatal(err)
	}
	historical, err := database.CreateMessage(ctx, CreateMessageParams{
		ConversationID: parent.ConversationID, Type: MessageTypeAgent,
		LLMData: llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{
			Type: llm.ContentTypeText, Text: "historical answer",
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := database.CreateBtwReaderConversation(ctx, CreateBtwReaderConversationParams{
		SlugBase: "btw-frozen-context", ParentID: parent.ConversationID,
		ParentPointer: BtwParentPointer{
			Generation: parent.CurrentGeneration,
			SequenceID: historical.SequenceID,
		},
		ThinkingLevel: "high",
		SystemMessage: llm.UserStringMessage("reader restriction"),
		UserMessage:   llm.UserStringMessage("side question"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if child.ParentConversationID == nil || *child.ParentConversationID != parent.ConversationID {
		t.Fatalf("child parent = %v", child.ParentConversationID)
	}
	childOptions := ParseConversationOptions(child.ConversationOptions)
	if childOptions.Kind != BtwReaderKind || childOptions.ThinkingLevel != "high" {
		t.Fatalf("options = %s", child.ConversationOptions)
	}
	if childOptions.ParentPointer == nil ||
		childOptions.ParentPointer.Generation != parent.CurrentGeneration ||
		childOptions.ParentPointer.SequenceID != historical.SequenceID {
		t.Fatalf("frozen context pointer = %#v", childOptions)
	}
	childMessages, err := database.ListMessages(ctx, child.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if len(childMessages) != 2 || childMessages[0].Type != string(MessageTypeSystem) ||
		childMessages[1].Type != string(MessageTypeUser) || !child.AgentWorking {
		t.Fatalf("atomic child initialization = %#v, working=%t", childMessages, child.AgentWorking)
	}
	for _, message := range childMessages {
		if message.LlmData != nil && (strings.Contains(*message.LlmData, "frozen") ||
			strings.Contains(*message.LlmData, "historical answer")) {
			t.Fatalf("child copied parent text: %#v", message)
		}
	}
}

func TestCreateBtwReaderConversationInitializationRollback(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()
	parent, err := database.CreateConversation(ctx, stringPtr("parent"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	conversationID, err := GenerateConversationID()
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.CreateBtwReaderConversation(ctx, CreateBtwReaderConversationParams{
		ConversationID: conversationID,
		SlugBase:       "btw-rollback",
		ParentID:       parent.ConversationID,
		ParentPointer: BtwParentPointer{
			Generation: parent.CurrentGeneration,
		},
		SystemMessage: llm.UserStringMessage("restriction"),
		UserMessage:   llm.UserStringMessage("question"),
		UserData:      make(chan struct{}),
	})
	if err == nil {
		t.Fatal("expected initialization failure")
	}
	if _, err := database.GetConversationByID(ctx, conversationID); err == nil {
		t.Fatal("failed initialization left child conversation")
	}
	if messages, err := database.ListMessages(ctx, conversationID); err != nil || len(messages) != 0 {
		t.Fatalf("failed initialization left messages: %#v, %v", messages, err)
	}
	if children, err := database.GetSubagents(ctx, parent.ConversationID); err != nil || len(children) != 0 {
		t.Fatalf("failed initialization left child listing: %#v, %v", children, err)
	}
}

func TestConversationService_Create(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	tests := []struct {
		name string
		slug *string
	}{
		{
			name: "with slug",
			slug: stringPtr("test-conversation"),
		},
		{
			name: "without slug",
			slug: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conv, err := db.CreateConversation(ctx, tt.slug, true, nil, nil, ConversationOptions{})
			if err != nil {
				t.Errorf("Create() error = %v", err)
				return
			}

			if conv.ConversationID == "" {
				t.Error("Expected non-empty conversation ID")
			}

			if tt.slug != nil {
				if conv.Slug == nil || *conv.Slug != *tt.slug {
					t.Errorf("Expected slug %v, got %v", tt.slug, conv.Slug)
				}
			} else {
				if conv.Slug != nil {
					t.Errorf("Expected nil slug, got %v", conv.Slug)
				}
			}

			if conv.CreatedAt.IsZero() {
				t.Error("Expected non-zero created_at time")
			}

			if conv.UpdatedAt.IsZero() {
				t.Error("Expected non-zero updated_at time")
			}
		})
	}
}

func TestConversationService_GetByID(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create a test conversation
	created, err := db.CreateConversation(ctx, stringPtr("test-conversation"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation: %v", err)
	}

	// Test getting existing conversation
	conv, err := db.GetConversationByID(ctx, created.ConversationID)
	if err != nil {
		t.Errorf("GetByID() error = %v", err)
		return
	}

	if conv.ConversationID != created.ConversationID {
		t.Errorf("Expected conversation ID %s, got %s", created.ConversationID, conv.ConversationID)
	}

	// Test getting non-existent conversation
	_, err = db.GetConversationByID(ctx, "non-existent")
	if err == nil {
		t.Error("Expected error for non-existent conversation")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("Expected 'not found' in error message, got: %v", err)
	}
}

func TestConversationService_GetBySlug(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create a test conversation with slug
	created, err := db.CreateConversation(ctx, stringPtr("test-slug"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation: %v", err)
	}

	// Test getting by existing slug
	conv, err := db.GetConversationBySlug(ctx, "test-slug")
	if err != nil {
		t.Errorf("GetBySlug() error = %v", err)
		return
	}

	if conv.ConversationID != created.ConversationID {
		t.Errorf("Expected conversation ID %s, got %s", created.ConversationID, conv.ConversationID)
	}

	// Test getting by non-existent slug
	_, err = db.GetConversationBySlug(ctx, "non-existent-slug")
	if err == nil {
		t.Error("Expected error for non-existent slug")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("Expected 'not found' in error message, got: %v", err)
	}
}

func TestConversationService_UpdateSlug(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create a test conversation
	created, err := db.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation: %v", err)
	}

	// Update the slug
	newSlug := "updated-slug"
	updated, err := db.UpdateConversationSlug(ctx, created.ConversationID, newSlug, NameUser, "")
	if err != nil {
		t.Errorf("UpdateSlug() error = %v", err)
		return
	}

	if updated.Slug == nil || *updated.Slug != newSlug {
		t.Errorf("Expected slug %s, got %v", newSlug, updated.Slug)
	}

	// Note: SQLite CURRENT_TIMESTAMP has second precision, so we check >= instead of >
	if updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Errorf("Expected updated_at %v to be >= created updated_at %v", updated.UpdatedAt, created.UpdatedAt)
	}
}

func TestConversationService_List(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create multiple test conversations
	for i := range 5 {
		slug := stringPtr("conversation-" + string(rune('a'+i)))
		_, err := db.CreateConversation(ctx, slug, true, nil, nil, ConversationOptions{})
		if err != nil {
			t.Fatalf("Failed to create test conversation %d: %v", i, err)
		}
	}

	// Test listing with pagination
	conversations, err := db.ListConversations(ctx, 3, 0)
	if err != nil {
		t.Errorf("List() error = %v", err)
		return
	}

	if len(conversations) != 3 {
		t.Errorf("Expected 3 conversations, got %d", len(conversations))
	}

	// The query orders by updated_at DESC, but without sleeps all timestamps
	// may be identical, so we just verify we got the expected count
}

func TestConversationService_Search(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create test conversations with different slugs
	testCases := []string{"project-alpha", "project-beta", "work-task", "personal-note"}
	for _, slug := range testCases {
		_, err := db.CreateConversation(ctx, stringPtr(slug), true, nil, nil, ConversationOptions{})
		if err != nil {
			t.Fatalf("Failed to create test conversation with slug %s: %v", slug, err)
		}
	}

	// Search for "project" should return 2 conversations
	results, err := db.SearchConversations(ctx, "project", 10, 0)
	if err != nil {
		t.Errorf("Search() error = %v", err)
		return
	}

	if len(results) != 2 {
		t.Errorf("Expected 2 search results, got %d", len(results))
	}

	// Verify the results contain "project"
	for _, conv := range results {
		if conv.Slug == nil || !strings.Contains(*conv.Slug, "project") {
			t.Errorf("Expected conversation slug to contain 'project', got %v", conv.Slug)
		}
	}
}

func TestConversationService_Touch(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create a test conversation
	created, err := db.CreateConversation(ctx, stringPtr("test-conversation"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation: %v", err)
	}

	// Touch the conversation
	err = db.QueriesTx(ctx, func(q *generated.Queries) error {
		return q.UpdateConversationTimestamp(ctx, created.ConversationID)
	})
	if err != nil {
		t.Errorf("Touch() error = %v", err)
		return
	}

	// Verify updated_at was changed
	updated, err := db.GetConversationByID(ctx, created.ConversationID)
	if err != nil {
		t.Fatalf("Failed to get conversation after touch: %v", err)
	}

	// Note: SQLite CURRENT_TIMESTAMP has second precision, so we check >= instead of >
	if updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Errorf("Expected updated_at %v to be >= created updated_at %v", updated.UpdatedAt, created.UpdatedAt)
	}
}

func TestConversationService_Delete(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create a test conversation
	created, err := db.CreateConversation(ctx, stringPtr("test-conversation"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation: %v", err)
	}

	// Delete the conversation
	err = db.QueriesTx(ctx, func(q *generated.Queries) error {
		return q.DeleteConversation(ctx, created.ConversationID)
	})
	if err != nil {
		t.Errorf("Delete() error = %v", err)
		return
	}

	// Verify it's gone
	_, err = db.GetConversationByID(ctx, created.ConversationID)
	if err == nil {
		t.Error("Expected error when getting deleted conversation")
	}
}

func TestConversationService_Count(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Initial count should be 0
	var count int64
	err := db.Queries(ctx, func(q *generated.Queries) error {
		var err error
		count, err = q.CountConversations(ctx)
		return err
	})
	if err != nil {
		t.Errorf("Count() error = %v", err)
		return
	}
	if count != 0 {
		t.Errorf("Expected initial count 0, got %d", count)
	}

	// Create test conversations
	for i := range 3 {
		_, err := db.CreateConversation(ctx, stringPtr("conversation-"+string(rune('a'+i))), true, nil, nil, ConversationOptions{})
		if err != nil {
			t.Fatalf("Failed to create test conversation %d: %v", i, err)
		}
	}

	// Count should now be 3
	err = db.Queries(ctx, func(q *generated.Queries) error {
		var err error
		count, err = q.CountConversations(ctx)
		return err
	})
	if err != nil {
		t.Errorf("Count() error = %v", err)
		return
	}
	if count != 3 {
		t.Errorf("Expected count 3, got %d", count)
	}
}

func TestConversationService_MultipleNullSlugs(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create multiple conversations with null slugs - this should not fail
	conv1, err := db.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Errorf("Create() first conversation error = %v", err)
		return
	}

	conv2, err := db.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Errorf("Create() second conversation error = %v", err)
		return
	}

	// Both should have null slugs
	if conv1.Slug != nil {
		t.Errorf("Expected first conversation slug to be nil, got %v", conv1.Slug)
	}
	if conv2.Slug != nil {
		t.Errorf("Expected second conversation slug to be nil, got %v", conv2.Slug)
	}

	// They should have different IDs
	if conv1.ConversationID == conv2.ConversationID {
		t.Error("Expected different conversation IDs")
	}
}

func TestConversationService_SlugUniquenessWhenNotNull(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	// Using db directly instead of service
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create first conversation with a slug
	_, err := db.CreateConversation(ctx, stringPtr("unique-slug"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Errorf("Create() first conversation error = %v", err)
		return
	}

	// Try to create second conversation with the same slug - this should fail
	_, err = db.CreateConversation(ctx, stringPtr("unique-slug"), true, nil, nil, ConversationOptions{})
	if err == nil {
		t.Error("Expected error when creating conversation with duplicate slug")
		return
	}

	// Verify the error is related to uniqueness constraint
	if !strings.Contains(err.Error(), "UNIQUE constraint failed") {
		t.Errorf("Expected UNIQUE constraint error, got: %v", err)
	}
}

func TestConversationService_ArchiveUnarchive(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create a test conversation
	conv, err := db.CreateConversation(ctx, stringPtr("test-conversation"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation: %v", err)
	}

	// Store original updated_at timestamp
	originalUpdatedAt := conv.UpdatedAt

	// Test ArchiveConversation
	archivedConv, err := db.ArchiveConversation(ctx, conv.ConversationID)
	if err != nil {
		t.Errorf("ArchiveConversation() error = %v", err)
	}

	if !archivedConv.Archived {
		t.Error("Expected conversation to be archived")
	}

	// Verify that updated_at was NOT modified by archiving
	if archivedConv.UpdatedAt != originalUpdatedAt {
		t.Errorf("ArchiveConversation should not modify updated_at: got %v, want %v", archivedConv.UpdatedAt, originalUpdatedAt)
	}

	// Test UnarchiveConversation
	unarchivedConv, err := db.UnarchiveConversation(ctx, conv.ConversationID)
	if err != nil {
		t.Errorf("UnarchiveConversation() error = %v", err)
	}

	if unarchivedConv.Archived {
		t.Error("Expected conversation to be unarchived")
	}

	// Verify that updated_at was NOT modified by unarchiving
	if unarchivedConv.UpdatedAt != originalUpdatedAt {
		t.Errorf("UnarchiveConversation should not modify updated_at: got %v, want %v", unarchivedConv.UpdatedAt, originalUpdatedAt)
	}
}

func TestConversationService_ListArchivedConversations(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create test conversations
	conv1, err := db.CreateConversation(ctx, stringPtr("test-conversation-1"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation 1: %v", err)
	}

	conv2, err := db.CreateConversation(ctx, stringPtr("test-conversation-2"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation 2: %v", err)
	}

	// Archive both conversations
	_, err = db.ArchiveConversation(ctx, conv1.ConversationID)
	if err != nil {
		t.Fatalf("Failed to archive conversation 1: %v", err)
	}

	_, err = db.ArchiveConversation(ctx, conv2.ConversationID)
	if err != nil {
		t.Fatalf("Failed to archive conversation 2: %v", err)
	}

	// Test ListArchivedConversations
	conversations, err := db.ListArchivedConversations(ctx, 10, 0)
	if err != nil {
		t.Errorf("ListArchivedConversations() error = %v", err)
	}

	if len(conversations) != 2 {
		t.Errorf("Expected 2 archived conversations, got %d", len(conversations))
	}

	// Check that all returned conversations are archived
	for _, conv := range conversations {
		if !conv.Archived {
			t.Error("Expected all conversations to be archived")
			break
		}
	}
}

func TestConversationService_SearchArchivedConversations(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create test conversations
	conv1, err := db.CreateConversation(ctx, stringPtr("test-conversation-search-1"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation 1: %v", err)
	}

	conv2, err := db.CreateConversation(ctx, stringPtr("another-conversation"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation 2: %v", err)
	}

	// Archive both conversations
	_, err = db.ArchiveConversation(ctx, conv1.ConversationID)
	if err != nil {
		t.Fatalf("Failed to archive conversation 1: %v", err)
	}

	_, err = db.ArchiveConversation(ctx, conv2.ConversationID)
	if err != nil {
		t.Fatalf("Failed to archive conversation 2: %v", err)
	}

	// Test SearchArchivedConversations
	conversations, err := db.SearchArchivedConversations(ctx, "test-conversation", 10, 0)
	if err != nil {
		t.Errorf("SearchArchivedConversations() error = %v", err)
	}

	if len(conversations) != 1 {
		t.Errorf("Expected 1 archived conversation matching search, got %d", len(conversations))
	}

	if len(conversations) > 0 && conversations[0].Slug == nil {
		t.Error("Expected conversation to have a slug")
	} else if len(conversations) > 0 && !strings.Contains(*conversations[0].Slug, "test-conversation") {
		t.Errorf("Expected conversation slug to contain 'test-conversation', got %s", *conversations[0].Slug)
	}
}

func TestConversationService_DeleteConversation(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create a test conversation
	conv, err := db.CreateConversation(ctx, stringPtr("test-conversation-to-delete"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation: %v", err)
	}

	// Add a message to the conversation
	_, err = db.CreateMessage(ctx, CreateMessageParams{
		ConversationID: conv.ConversationID,
		Type:           MessageTypeUser,
		LLMData:        map[string]string{"text": "test message"},
	})
	if err != nil {
		t.Fatalf("Failed to create test message: %v", err)
	}

	// Test DeleteConversation
	err = db.DeleteConversation(ctx, conv.ConversationID)
	if err != nil {
		t.Errorf("DeleteConversation() error = %v", err)
	}

	// Verify conversation is deleted
	_, err = db.GetConversationByID(ctx, conv.ConversationID)
	if err == nil {
		t.Error("Expected error when getting deleted conversation, got none")
	}
}

func TestConversationService_UpdateConversationCwd(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Create a test conversation
	conv, err := db.CreateConversation(ctx, stringPtr("test-conversation-cwd"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("Failed to create test conversation: %v", err)
	}

	// Test UpdateConversationCwd
	newCwd := "/test/new/working/directory"
	err = db.UpdateConversationCwd(ctx, conv.ConversationID, newCwd)
	if err != nil {
		t.Errorf("UpdateConversationCwd() error = %v", err)
	}

	// Verify the cwd was updated
	updatedConv, err := db.GetConversationByID(ctx, conv.ConversationID)
	if err != nil {
		t.Fatalf("Failed to get updated conversation: %v", err)
	}

	if updatedConv.Cwd == nil {
		t.Error("Expected conversation to have a cwd")
	} else if *updatedConv.Cwd != newCwd {
		t.Errorf("Expected cwd %s, got %s", newCwd, *updatedConv.Cwd)
	}
}

func TestArchivedConversations_SortedByUpdatedAt_NotArchiveTime(t *testing.T) {
	// This test verifies the fix for a bug where archiving a conversation
	// would update its updated_at timestamp, causing archived conversations
	// to be sorted by archive time rather than by their last activity time.
	//
	// The correct behavior is: archived conversations should be sorted by
	// updated_at (which reflects the last message/activity time), NOT by
	// when they were archived.
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Three conversations with different activity times. An imported
	// conversation keeps its updated_at; SQLite's CURRENT_TIMESTAMP is to
	// the second, so conversations created here could tie.
	//
	// Activity order (oldest to newest): A < C < B
	convA := importConversationAt(t, db, "conv-oldest-activity", time.Date(2024, 1, 1, 10, 0, 0, 0, time.UTC))
	convB := importConversationAt(t, db, "conv-newest-activity", time.Date(2024, 1, 1, 14, 0, 0, 0, time.UTC))
	convC := importConversationAt(t, db, "conv-middle-activity", time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC))

	// Archive in a DIFFERENT order than activity order: C first, then B, then A.
	// If archive incorrectly bumps updated_at, the sort order would follow
	// archive order instead of activity order.
	_, err := db.ArchiveConversation(ctx, convC.ConversationID)
	if err != nil {
		t.Fatalf("Failed to archive conv C: %v", err)
	}
	_, err = db.ArchiveConversation(ctx, convB.ConversationID)
	if err != nil {
		t.Fatalf("Failed to archive conv B: %v", err)
	}
	_, err = db.ArchiveConversation(ctx, convA.ConversationID)
	if err != nil {
		t.Fatalf("Failed to archive conv A: %v", err)
	}

	// List archived conversations - should be ordered by updated_at DESC
	// Expected order: B (14:00), C (12:00), A (10:00)
	archived, err := db.ListArchivedConversations(ctx, 10, 0)
	if err != nil {
		t.Fatalf("ListArchivedConversations() error = %v", err)
	}

	if len(archived) != 3 {
		t.Fatalf("Expected 3 archived conversations, got %d", len(archived))
	}

	// Verify sort order is by activity time (updated_at), not archive time
	expectedOrder := []string{convB.ConversationID, convC.ConversationID, convA.ConversationID}
	for i, expected := range expectedOrder {
		if archived[i].ConversationID != expected {
			t.Errorf("Position %d: expected conversation %s, got %s", i, expected, archived[i].ConversationID)
		}
	}

	// Also verify that updated_at values were NOT changed by archiving
	for _, conv := range archived {
		switch conv.ConversationID {
		case convA.ConversationID:
			if !strings.Contains(conv.UpdatedAt.Format(time.DateTime), "2024-01-01 10:00:00") {
				t.Errorf("Conv A updated_at should be 2024-01-01 10:00:00, got %v", conv.UpdatedAt)
			}
		case convB.ConversationID:
			if !strings.Contains(conv.UpdatedAt.Format(time.DateTime), "2024-01-01 14:00:00") {
				t.Errorf("Conv B updated_at should be 2024-01-01 14:00:00, got %v", conv.UpdatedAt)
			}
		case convC.ConversationID:
			if !strings.Contains(conv.UpdatedAt.Format(time.DateTime), "2024-01-01 12:00:00") {
				t.Errorf("Conv C updated_at should be 2024-01-01 12:00:00, got %v", conv.UpdatedAt)
			}
		}
	}
}

func TestArchiveDoesNotChangeUpdatedAt(t *testing.T) {
	// Directly verify that archiving/unarchiving does not modify updated_at
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// A conversation with a known updated_at.
	conv := importConversationAt(t, db, "test-archive-timestamp", time.Date(2024, 6, 15, 9, 30, 0, 0, time.UTC))

	// Archive the conversation
	archived, err := db.ArchiveConversation(ctx, conv.ConversationID)
	if err != nil {
		t.Fatalf("ArchiveConversation() error = %v", err)
	}

	// Verify updated_at was NOT changed
	if !strings.Contains(archived.UpdatedAt.Format(time.DateTime), "2024-06-15 09:30:00") {
		t.Errorf("ArchiveConversation should not change updated_at: expected 2024-06-15 09:30:00, got %v", archived.UpdatedAt)
	}

	// Unarchive the conversation
	unarchived, err := db.UnarchiveConversation(ctx, conv.ConversationID)
	if err != nil {
		t.Fatalf("UnarchiveConversation() error = %v", err)
	}

	// Verify updated_at was NOT changed by unarchive either
	if !strings.Contains(unarchived.UpdatedAt.Format(time.DateTime), "2024-06-15 09:30:00") {
		t.Errorf("UnarchiveConversation should not change updated_at: expected 2024-06-15 09:30:00, got %v", unarchived.UpdatedAt)
	}
}

func TestUnarchivePreservesSortOrder(t *testing.T) {
	// When a conversation is unarchived, it should return to the active list
	// at its original position based on updated_at, not jump to the top
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Three conversations with known activity times: old < mid < new
	convOld := importConversationAt(t, db, "conv-old", time.Date(2024, 1, 1, 8, 0, 0, 0, time.UTC))
	convMid := importConversationAt(t, db, "conv-mid", time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC))
	convNew := importConversationAt(t, db, "conv-new", time.Date(2024, 1, 1, 16, 0, 0, 0, time.UTC))

	// Archive the middle conversation, then unarchive it
	_, err := db.ArchiveConversation(ctx, convMid.ConversationID)
	if err != nil {
		t.Fatalf("Failed to archive conv-mid: %v", err)
	}
	_, err = db.UnarchiveConversation(ctx, convMid.ConversationID)
	if err != nil {
		t.Fatalf("Failed to unarchive conv-mid: %v", err)
	}

	// List active conversations - mid should still be in its original position
	// Expected order: new (16:00), mid (12:00), old (08:00)
	conversations, err := db.ListConversations(ctx, 10, 0)
	if err != nil {
		t.Fatalf("ListConversations() error = %v", err)
	}

	if len(conversations) != 3 {
		t.Fatalf("Expected 3 conversations, got %d", len(conversations))
	}

	expectedOrder := []string{convNew.ConversationID, convMid.ConversationID, convOld.ConversationID}
	for i, expected := range expectedOrder {
		if conversations[i].ConversationID != expected {
			t.Errorf("Position %d: expected conversation %s, got %s",
				i, expected, conversations[i].ConversationID)
		}
	}
}

func TestSplitPreviewPacked(t *testing.T) {
	const ts = "2026-06-01T21:51:28Z" // exactly previewTimestampLen bytes
	tests := []struct {
		name          string
		packed        string
		wantPreview   string
		wantUpdatedAt string
	}{
		{"empty", "", "", ""},
		{"timestamp only", ts, "", ts},
		{"timestamp and text", ts + "hello world", "hello world", ts},
		{"shorter than timestamp", "abc", "", ""},
		{"citation markers stripped", ts + "answer\ue200cite\ue202turn1search0\ue201 next", "answer next", ts},
		{"multibyte text preserved", ts + "héllo\u00e9", "héllo\u00e9", ts},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			preview, updatedAt := splitPreviewPacked(tt.packed)
			if preview != tt.wantPreview {
				t.Errorf("preview = %q, want %q", preview, tt.wantPreview)
			}
			if updatedAt != tt.wantUpdatedAt {
				t.Errorf("updatedAt = %q, want %q", updatedAt, tt.wantUpdatedAt)
			}
		})
	}
}

func TestQueuedMessages(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	conv, err := db.CreateConversation(ctx, stringPtr("queued-test"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	id := conv.ConversationID

	// Fresh conversation defaults to an empty array.
	if got := ParseQueuedMessages(conv.QueuedMessages); len(got) != 0 {
		t.Fatalf("new conversation queued_messages = %v, want empty", got)
	}

	// Append two messages.
	for _, qm := range []QueuedMessage{
		{ID: "a", Llm: []byte(`{"role":"user"}`), CreatedAt: time.Now(), Model: "m1"},
		{ID: "b", Llm: []byte(`{"role":"user"}`), CreatedAt: time.Now(), Model: "m1"},
	} {
		if _, err := db.AppendQueuedMessage(ctx, id, qm, SentDraft{}); err != nil {
			t.Fatalf("AppendQueuedMessage: %v", err)
		}
	}

	after, err := db.GetConversationByID(ctx, id)
	if err != nil {
		t.Fatalf("GetConversationByID: %v", err)
	}
	got := ParseQueuedMessages(after.QueuedMessages)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("after append, queued = %+v, want [a b] in order", got)
	}

	// Remove one by id.
	if _, err := db.RemoveQueuedMessages(ctx, id, "a"); err != nil {
		t.Fatalf("RemoveQueuedMessages: %v", err)
	}
	after, _ = db.GetConversationByID(ctx, id)
	got = ParseQueuedMessages(after.QueuedMessages)
	if len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("after remove, queued = %+v, want [b]", got)
	}

	// Clear.
	if _, err := db.ClearQueuedMessages(ctx, id); err != nil {
		t.Fatalf("ClearQueuedMessages: %v", err)
	}
	after, _ = db.GetConversationByID(ctx, id)
	if after.QueuedMessages != "[]" {
		t.Fatalf("after clear, queued_messages = %q, want []", after.QueuedMessages)
	}
}

func TestQueuedTranscriptionLifecycle(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()

	parent, err := database.CreateConversation(ctx, stringPtr("queued-transcription"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	queued := QueuedMessage{
		ID:        "transcription-1",
		CreatedAt: time.Now().UTC(),
		Model:     "predictable",
		Kind:      QueuedMessageKindTranscription,
		State:     QueuedMessageStateWorking,
		Transcription: &QueuedTranscription{
			MediaPath: "/tmp/a.webm",
		},
	}
	updatedParent, created, err := database.CreateQueuedTranscription(ctx, parent.ConversationID, queued, SentDraft{})
	if err != nil {
		t.Fatal(err)
	}
	if created.Transcription.MediaPath != "/tmp/a.webm" {
		t.Fatalf("created transcription = %#v", created.Transcription)
	}
	persisted := ParseQueuedMessages(updatedParent.QueuedMessages)
	if len(persisted) != 1 || persisted[0].Kind != QueuedMessageKindTranscription || persisted[0].State != QueuedMessageStateWorking {
		t.Fatalf("persisted queue = %#v", persisted)
	}
	if len(persisted[0].Llm) != 0 {
		t.Fatalf("working transcription has llm payload: %s", persisted[0].Llm)
	}

	readyLLM := json.RawMessage(`{"Role":0,"Content":[{"Type":2,"Text":"hello"}]}`)
	_, ready, err := database.UpdateQueuedMessage(ctx, parent.ConversationID, queued.ID, func(qm *QueuedMessage) error {
		qm.State = QueuedMessageStateReady
		qm.Llm = readyLLM
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if ready.State != QueuedMessageStateReady || string(ready.Llm) != string(readyLLM) {
		t.Fatalf("ready item = %#v", ready)
	}

	_, _, err = database.UpdateQueuedMessage(ctx, parent.ConversationID, "missing", func(*QueuedMessage) error { return nil })
	if !errors.Is(err, ErrQueuedMessageNotFound) {
		t.Fatalf("missing update error = %v", err)
	}
}

func TestRetryQueuedTranscriptionIsAtomic(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()

	parent, err := database.CreateConversation(ctx, stringPtr("retry-transcription"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	queued := QueuedMessage{
		ID:        "retry-1",
		Llm:       json.RawMessage(`{"Role":0}`),
		CreatedAt: time.Now().UTC(),
		Model:     "predictable",
		Kind:      QueuedMessageKindTranscription,
		State:     QueuedMessageStateFailed,
		Error:     "first attempt failed",
		Transcription: &QueuedTranscription{
			MediaPath: "/tmp/a.webm",
			Audit:     json.RawMessage(`[{"Role":1}]`),
		},
	}
	if _, err := database.AppendQueuedMessage(ctx, parent.ConversationID, queued, SentDraft{}); err != nil {
		t.Fatal(err)
	}

	_, retried, err := database.RetryQueuedTranscription(ctx, parent.ConversationID, queued.ID)
	if err != nil {
		t.Fatal(err)
	}
	if retried.State != QueuedMessageStateWorking || retried.Error != "" ||
		len(retried.Transcription.Audit) != 0 {
		t.Fatalf("retried item = %#v", retried)
	}

	_, _, err = database.RetryQueuedTranscription(ctx, parent.ConversationID, queued.ID)
	if !errors.Is(err, ErrQueuedMessageNotRetryable) {
		t.Fatalf("duplicate retry error = %v", err)
	}
	children, err := database.GetSubagents(ctx, parent.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 0 {
		t.Fatalf("children after duplicate retry = %d, want 0", len(children))
	}
}

// TestCreateMessageRemoveQueuedIDAtomic verifies that RemoveQueuedID drops the
// matching queued entry in the SAME Tx as the INSERT, so the real immutable
func TestCreateMessageRemoveQueuedIDAtomic(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	conv, err := db.CreateConversation(ctx, stringPtr("atomic-drain"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	id := conv.ConversationID

	for _, qm := range []QueuedMessage{
		{ID: "keep", Llm: []byte(`{"role":"user"}`), CreatedAt: time.Now(), Model: "m"},
		{ID: "drain", Llm: []byte(`{"role":"user"}`), CreatedAt: time.Now(), Model: "m"},
	} {
		if _, err := db.AppendQueuedMessage(ctx, id, qm, SentDraft{}); err != nil {
			t.Fatalf("AppendQueuedMessage: %v", err)
		}
	}

	// Insert a real user row AND remove the "drain" entry in one Tx.
	if _, err := db.CreateMessage(ctx, CreateMessageParams{
		ConversationID: id,
		Type:           MessageTypeUser,
		LLMData:        map[string]any{"Role": 0},
		UsageData:      map[string]any{},
		BumpTimestamp:  true,
		RemoveQueuedID: "drain",
	}); err != nil {
		t.Fatalf("CreateMessage with RemoveQueuedID: %v", err)
	}

	after, _ := db.GetConversationByID(ctx, id)
	got := ParseQueuedMessages(after.QueuedMessages)
	if len(got) != 1 || got[0].ID != "keep" {
		t.Fatalf("after atomic drain, queued = %+v, want [keep]", got)
	}
	msgs, err := db.ListMessages(ctx, id)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	users := 0
	for _, m := range msgs {
		if m.Type == string(MessageTypeUser) {
			users++
		}
	}
	if users != 1 {
		t.Fatalf("expected exactly 1 real user row after drain, got %d", users)
	}

	// A cancellation that wins the race with drain must not leave a parent
	// message behind. Missing queue identity aborts the entire INSERT Tx.
	if _, err := db.CreateMessage(ctx, CreateMessageParams{
		ConversationID: id,
		Type:           MessageTypeUser,
		LLMData:        map[string]any{"Role": 0},
		RemoveQueuedID: "already-cancelled",
	}); !errors.Is(err, ErrQueuedMessageNotFound) {
		t.Fatalf("missing RemoveQueuedID error = %v", err)
	}
	msgs, err = db.ListMessages(ctx, id)
	if err != nil {
		t.Fatalf("ListMessages after cancelled drain: %v", err)
	}
	users = 0
	for _, m := range msgs {
		if m.Type == string(MessageTypeUser) {
			users++
		}
	}
	if users != 1 {
		t.Fatalf("cancelled drain inserted a user row: got %d", users)
	}
}

// TestQueuedMessagesMutationStrictOnCorruptColumn verifies that append/remove
// REFUSE to clobber a corrupt-but-nonempty queued_messages column (MAJOR 5),
// while the lenient ParseQueuedMessages still returns empty for reads.
func TestQueuedMessagesMutationStrictOnCorruptColumn(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	conv, err := db.CreateConversation(ctx, stringPtr("corrupt-queue"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	id := conv.ConversationID

	// Write a corrupt (non-JSON) value directly.
	if err := db.QueriesTx(ctx, func(q *generated.Queries) error {
		return q.UpdateConversationQueuedMessages(ctx, generated.UpdateConversationQueuedMessagesParams{
			QueuedMessages: "{not json",
			ConversationID: id,
		})
	}); err != nil {
		t.Fatalf("seed corrupt column: %v", err)
	}

	// Mutations must error rather than overwrite with '[]'.
	if _, err := db.AppendQueuedMessage(ctx, id, QueuedMessage{ID: "x"}, SentDraft{}); err == nil {
		t.Fatal("AppendQueuedMessage on corrupt column: want error, got nil")
	}
	if _, err := db.RemoveQueuedMessages(ctx, id, "x"); err == nil {
		t.Fatal("RemoveQueuedMessages on corrupt column: want error, got nil")
	}
	// The corrupt data must still be intact (not clobbered).
	after, _ := db.GetConversationByID(ctx, id)
	if after.QueuedMessages != "{not json" {
		t.Fatalf("corrupt column was modified: %q", after.QueuedMessages)
	}
	// Lenient read returns empty (for render/Hydrate), strict returns error.
	if got := ParseQueuedMessages(after.QueuedMessages); len(got) != 0 {
		t.Fatalf("lenient parse want empty, got %+v", got)
	}
	if _, err := ParseQueuedMessagesStrict(after.QueuedMessages); err == nil {
		t.Fatal("ParseQueuedMessagesStrict want error on corrupt input")
	}
	// An explicit clear is still allowed (hard reset).
	if _, err := db.ClearQueuedMessages(ctx, id); err != nil {
		t.Fatalf("ClearQueuedMessages: %v", err)
	}
}

// PromoteDraft applies send-time overrides and clears is_draft in one
// transaction. Nil overrides keep the draft's persisted values; non-nil
// ones win; the returned row reflects the final state the loop must pin
// to. A second promote (or one on a never-draft row) reports
// ErrConversationNotDraft and applies nothing.
func TestPromoteDraftAtomicOverrides(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := t.Context()

	origModel := "model-orig"
	origCwd := "/tmp/orig"
	draft, err := db.CreateDraftConversation(ctx, &origCwd, &origModel, ConversationOptions{}, "body")
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}

	// Promote with all overrides.
	newModel := "model-new"
	newCwd := "/tmp/new"
	opts := ConversationOptions{ThinkingLevel: "high"}
	promoted, err := db.PromoteDraft(ctx, draft.ConversationID, &newCwd, &newModel, &opts)
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	// The text stays for the send's write to clear what it consumed.
	if promoted.IsDraft || promoted.Draft != "body" {
		t.Fatalf("promoted: is_draft=%v draft=%q, want false and the text kept", promoted.IsDraft, promoted.Draft)
	}
	if promoted.Model == nil || *promoted.Model != newModel {
		t.Fatalf("promoted model: got %v, want %q", promoted.Model, newModel)
	}
	if promoted.Cwd == nil || *promoted.Cwd != newCwd {
		t.Fatalf("promoted cwd: got %v, want %q", promoted.Cwd, newCwd)
	}
	if got := ParseConversationOptions(promoted.ConversationOptions); got.ThinkingLevel != "high" {
		t.Fatalf("promoted options: got %+v", got)
	}

	// A second promote loses the race: ErrConversationNotDraft, nothing applied.
	stale := "model-stale"
	if _, err := db.PromoteDraft(ctx, draft.ConversationID, nil, &stale, nil); !errors.Is(err, ErrConversationNotDraft) {
		t.Fatalf("second promote: want ErrConversationNotDraft, got %v", err)
	}
	after, err := db.GetConversationByID(ctx, draft.ConversationID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if after.Model == nil || *after.Model != newModel {
		t.Fatalf("lost-race promote mutated model: got %v", after.Model)
	}

	// Nil overrides keep the draft's persisted values.
	draft2, err := db.CreateDraftConversation(ctx, &origCwd, &origModel, ConversationOptions{ThinkingLevel: "low"}, "body2")
	if err != nil {
		t.Fatalf("create draft2: %v", err)
	}
	promoted2, err := db.PromoteDraft(ctx, draft2.ConversationID, nil, nil, nil)
	if err != nil {
		t.Fatalf("promote2: %v", err)
	}
	if promoted2.Model == nil || *promoted2.Model != origModel {
		t.Fatalf("promote2 model: got %v, want %q", promoted2.Model, origModel)
	}
	if promoted2.Cwd == nil || *promoted2.Cwd != origCwd {
		t.Fatalf("promote2 cwd: got %v, want %q", promoted2.Cwd, origCwd)
	}
	if got := ParseConversationOptions(promoted2.ConversationOptions); got.ThinkingLevel != "low" {
		t.Fatalf("promote2 options clobbered: got %+v", got)
	}
}

// TestListConversationsParticipants verifies that the conversation list
// queries collect each exe.dev author and authored-message count, sorted by
// email, ignoring messages with no author.
func TestListConversationsParticipants(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	shared, err := db.CreateConversation(ctx, stringPtr("shared"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("create shared: %v", err)
	}
	// bob first, then alice, then bob again: participants must come back sorted
	// by email with counts, not in insertion order.
	for _, email := range []string{"bob@example.com", "alice@example.com", "bob@example.com"} {
		if _, err := db.CreateMessage(ctx, CreateMessageParams{
			ConversationID: shared.ConversationID,
			Type:           MessageTypeUser,
			UserEmail:      email,
		}); err != nil {
			t.Fatalf("create user msg: %v", err)
		}
	}
	// An agent reply and an unauthenticated user message contribute nobody.
	if _, err := db.CreateMessage(ctx, CreateMessageParams{
		ConversationID: shared.ConversationID,
		Type:           MessageTypeAgent,
	}); err != nil {
		t.Fatalf("create agent msg: %v", err)
	}
	if _, err := db.CreateMessage(ctx, CreateMessageParams{
		ConversationID: shared.ConversationID,
		Type:           MessageTypeUser,
	}); err != nil {
		t.Fatalf("create anonymous user msg: %v", err)
	}

	// A conversation whose only message has no author has no participants.
	anon, err := db.CreateConversation(ctx, stringPtr("anon"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatalf("create anon: %v", err)
	}
	if _, err := db.CreateMessage(ctx, CreateMessageParams{
		ConversationID: anon.ConversationID,
		Type:           MessageTypeUser,
	}); err != nil {
		t.Fatalf("create anon msg: %v", err)
	}

	// check asserts that every wanted conversation appears in items with
	// exactly the expected participants.
	check := func(name string, items []ConversationListItem, want map[string][]ConversationParticipant) {
		t.Helper()
		got := make(map[string][]ConversationParticipant, len(items))
		for _, item := range items {
			got[item.ConversationID] = item.Participants
		}
		for id, wantParticipants := range want {
			participants, ok := got[id]
			if !ok {
				t.Errorf("%s: conversation %s missing from results", name, id)
				continue
			}
			if !slices.Equal(participants, wantParticipants) {
				t.Errorf("%s: participants for %s = %v, want %v", name, id, participants, wantParticipants)
			}
		}
	}
	both := map[string][]ConversationParticipant{
		shared.ConversationID: {
			{Email: "alice@example.com", MessageCount: 1},
			{Email: "bob@example.com", MessageCount: 2},
		},
		anon.ConversationID: nil,
	}
	onlyShared := map[string][]ConversationParticipant{
		shared.ConversationID: {
			{Email: "alice@example.com", MessageCount: 1},
			{Email: "bob@example.com", MessageCount: 2},
		},
	}

	items, err := db.ListConversations(ctx, 10, 0)
	if err != nil {
		t.Fatalf("ListConversations: %v", err)
	}
	check("ListConversations", items, both)

	items, err = db.ListAllConversations(ctx, 10, 0)
	if err != nil {
		t.Fatalf("ListAllConversations: %v", err)
	}
	check("ListAllConversations", items, both)

	items, err = db.SearchConversations(ctx, "shared", 10, 0)
	if err != nil {
		t.Fatalf("SearchConversations: %v", err)
	}
	check("SearchConversations", items, onlyShared)

	items, err = db.SearchConversationsWithMessages(ctx, "shared", 10, 0)
	if err != nil {
		t.Fatalf("SearchConversationsWithMessages: %v", err)
	}
	check("SearchConversationsWithMessages", items, onlyShared)

	hits, err := db.SearchConversationsFTS(ctx, "shared", false, 10, 0)
	if err != nil {
		t.Fatalf("SearchConversationsFTS: %v", err)
	}
	ftsItems := make([]ConversationListItem, len(hits))
	for i, h := range hits {
		ftsItems[i] = h.ConversationListItem
	}
	check("SearchConversationsFTS", ftsItems, onlyShared)
}

// TestDecodeParticipants covers the participants_json decoder directly: the
// conversation-list patch stream hashes the marshalled list, so the output
// must be sorted regardless of the order SQLite aggregated in, and an empty
// array must decode to nil so it stays out of the JSON entirely.
func TestDecodeParticipants(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want []ConversationParticipant
	}{
		{"empty array", "[]", nil},
		{
			"single",
			`[{"email":"alice@example.com","message_count":3}]`,
			[]ConversationParticipant{{Email: "alice@example.com", MessageCount: 3}},
		},
		{
			"unsorted",
			`[{"email":"bob@example.com","message_count":2},{"email":"alice@example.com","message_count":1}]`,
			[]ConversationParticipant{
				{Email: "alice@example.com", MessageCount: 1},
				{Email: "bob@example.com", MessageCount: 2},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodeParticipants(tt.raw)
			if err != nil {
				t.Fatalf("decodeParticipants(%q): %v", tt.raw, err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("decodeParticipants(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
	if _, err := decodeParticipants("not json"); err == nil {
		t.Error("decodeParticipants(\"not json\") = nil error, want error")
	}
}

func TestListFrozenParentMessagesReturnsExactPointerPrefix(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()
	parent, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	add := func(text string, excluded bool) int64 {
		t.Helper()
		message, err := database.CreateMessage(ctx, CreateMessageParams{
			ConversationID:      parent.ConversationID,
			Type:                MessageTypeUser,
			LLMData:             llm.UserStringMessage(text),
			ExcludedFromContext: excluded,
		})
		if err != nil {
			t.Fatal(err)
		}
		return message.SequenceID
	}
	add("system context", false)
	var cutoff int64
	for i := 0; i < 21; i++ {
		if i == 10 {
			add("excluded", true)
		}
		cutoff = add(fmt.Sprintf("message-%d", i), false)
	}
	add("later", false)
	messages, err := database.ListFrozenParentMessages(ctx, parent.ConversationID, BtwParentPointer{
		Generation: parent.CurrentGeneration,
		SequenceID: cutoff,
	})
	if err != nil || len(messages) != 22 {
		t.Fatalf("frozen messages = %d, %v", len(messages), err)
	}
	for _, message := range messages {
		if message.ExcludedFromContext || message.SequenceID > cutoff ||
			message.Generation != parent.CurrentGeneration {
			t.Fatalf("message outside exact pointer selection: %#v", message)
		}
	}
	var first llm.Message
	if err := json.Unmarshal([]byte(*messages[1].LlmData), &first); err != nil || first.Content[0].Text != "message-0" {
		t.Fatalf("oldest retained message = %#v, %v", first, err)
	}
}

func TestManagedBtwIdentityAndUserInitiatedScrubbing(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()
	parent, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := database.CreateBtwReaderConversation(ctx, CreateBtwReaderConversationParams{
		SlugBase:      "btw-identity",
		ParentID:      parent.ConversationID,
		ParentPointer: BtwParentPointer{Generation: 1, SequenceID: 0},
		SystemMessage: llm.UserStringMessage("reader"),
		UserMessage:   llm.UserStringMessage("question"),
	})
	if err != nil {
		t.Fatal(err)
	}
	identity, ok := ManagedBtwReaderIdentity(*reader)
	if !ok || identity.ConversationID != reader.ConversationID || identity.ParentConversationID != parent.ConversationID {
		t.Fatalf("identity=%#v ok=%t", identity, ok)
	}
	assertScrubbed := func(name string, conversation *generated.Conversation) {
		t.Helper()
		options := ParseConversationOptions(conversation.ConversationOptions)
		if options.Kind != "" || options.ParentPointer != nil || options.ThinkingLevel != "high" {
			t.Fatalf("%s retained managed identity: %#v", name, options)
		}
		if _, ok := ManagedBtwReaderIdentity(*conversation); ok {
			t.Fatalf("%s validated as BTW reader", name)
		}
	}

	stale, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{
		Kind:          BtwReaderKind,
		ParentPointer: &BtwParentPointer{Generation: 1, SequenceID: 2},
		ThinkingLevel: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	message, err := database.CreateMessage(ctx, CreateMessageParams{
		ConversationID: stale.ConversationID,
		Type:           MessageTypeUser,
		LLMData:        llm.UserStringMessage("ordinary"),
	})
	if err != nil {
		t.Fatal(err)
	}
	forked, err := database.ForkConversation(ctx, stale.ConversationID, message.SequenceID)
	if err != nil {
		t.Fatal(err)
	}
	assertScrubbed("user-initiated fork", forked)

	draft, err := database.CreateDraftConversation(ctx, nil, nil, ConversationOptions{
		Kind:          BtwReaderKind,
		ParentPointer: &BtwParentPointer{Generation: 1, SequenceID: 2},
		ThinkingLevel: "high",
	}, "draft")
	if err != nil {
		t.Fatal(err)
	}
	promoted, err := database.PromoteDraft(ctx, draft.ConversationID, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertScrubbed("promoted draft", promoted)

	malformed := *reader
	malformed.ConversationOptions = `{"kind":"btw_reader","parent_pointer":{"generation":0,"sequence_id":0}}`
	if _, ok := ManagedBtwReaderIdentity(malformed); ok {
		t.Fatal("malformed reader identity validated")
	}
}

// Recovery relies on the serialized form of a transcription item matching the
// ListConversationsWithQueuedTranscriptions filter; pin that here.
func TestListConversationsWithQueuedTranscriptions(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()

	plain, err := database.CreateConversation(ctx, stringPtr("plain-queue"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.AppendQueuedMessage(ctx, plain.ConversationID, QueuedMessage{ID: "plain", Llm: json.RawMessage(`{}`), CreatedAt: time.Now().UTC()}, SentDraft{}); err != nil {
		t.Fatal(err)
	}
	parent, err := database.CreateConversation(ctx, stringPtr("transcription-queue"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.AppendQueuedMessage(ctx, parent.ConversationID, QueuedMessage{
		ID: "t", Llm: json.RawMessage(`{}`), CreatedAt: time.Now().UTC(),
		Kind: QueuedMessageKindTranscription, State: QueuedMessageStateFailed,
		Transcription: &QueuedTranscription{MediaPath: "/tmp/a.webm"},
	}, SentDraft{}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ArchiveConversation(ctx, parent.ConversationID); err != nil {
		t.Fatal(err)
	}

	got, err := database.ListConversationsWithQueuedTranscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ConversationID != parent.ConversationID {
		t.Fatalf("conversations with queued transcriptions = %#v", got)
	}
}

// Every list and search query counts each listed conversation's subagents
// and running background jobs itself, so the list is one query.
func TestConversationListCounts(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := t.Context()

	parent, err := db.CreateConversation(ctx, stringPtr("counted-parent"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pid := parent.ConversationID
	for _, slug := range []string{"counted-child-a", "counted-child-b", "counted-child-c"} {
		if _, err := db.CreateSubagentConversation(ctx, slug, pid, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.QueriesTx(ctx, func(q *generated.Queries) error {
		for _, id := range []string{"running-1", "running-2", "exited"} {
			if err := q.InsertBackgroundJob(ctx, generated.InsertBackgroundJobParams{JobID: id, ConversationID: pid, StartedAt: time.Now()}); err != nil {
				return err
			}
		}
		_, err := q.MarkBackgroundJobExited(ctx, "exited")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	lists := map[string]func() ([]ConversationListItem, error){
		"ListConversations":    func() ([]ConversationListItem, error) { return db.ListConversations(ctx, 100, 0) },
		"ListAllConversations": func() ([]ConversationListItem, error) { return db.ListAllConversations(ctx, 100, 0) },
		"SearchConversations":  func() ([]ConversationListItem, error) { return db.SearchConversations(ctx, "counted-parent", 100, 0) },
		"SearchConversationsWithMessages": func() ([]ConversationListItem, error) {
			return db.SearchConversationsWithMessages(ctx, "counted-parent", 100, 0)
		},
		"SearchConversationsFTS": func() ([]ConversationListItem, error) {
			hits, err := db.SearchConversationsFTS(ctx, "counted-parent", false, 100, 0)
			items := make([]ConversationListItem, len(hits))
			for i, h := range hits {
				items[i] = h.ConversationListItem
			}
			return items, err
		},
	}
	for name, list := range lists {
		items, err := list()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		i := slices.IndexFunc(items, func(c ConversationListItem) bool { return c.ConversationID == pid })
		if i < 0 {
			t.Fatalf("%s: parent not listed", name)
		}
		if got := items[i]; got.SubagentCount != 3 || got.RunningBackgroundJobs != 2 {
			t.Errorf("%s: subagents %d, running jobs %d; want 3, 2", name, got.SubagentCount, got.RunningBackgroundJobs)
		}
	}
}

func TestCreateSubagentConversationInheritsToolSettings(t *testing.T) {
	for _, tc := range []struct {
		name        string
		tools       map[string]string
		noTools     bool
		newToolsOff bool
	}{
		{name: "defaults"},
		{name: "profile default off", newToolsOff: true},
		{name: "overrides", tools: map[string]string{"read_code": "on", "bash": "off"}},
		{name: "disable all", noTools: true},
		{name: "disable all with opt in", noTools: true, tools: map[string]string{"read_code": "on"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := setupTestDB(t)
			defer database.Close()
			ctx := t.Context()
			parent, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{
				ToolOverrides:        tc.tools,
				DisableAllTools:      tc.noTools,
				ToolsDefaultOff:      tc.newToolsOff,
				ThinkingLevel:        "high",
				Profile:              "Research",
				SystemPrompt:         "Parent only",
				DisableNotifications: true,
				EndOfTurnHooks:       []ConversationHook{{URL: "https://example.com/hook"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			child, err := database.CreateSubagentConversation(ctx, "helper", parent.ConversationID, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := ConversationOptions{ToolOverrides: tc.tools, DisableAllTools: tc.noTools, ToolsDefaultOff: tc.newToolsOff}
			if got := ParseConversationOptions(child.ConversationOptions); !reflect.DeepEqual(got, want) {
				t.Fatalf("child options = %+v, want %+v", got, want)
			}
			stored, err := database.GetConversationByID(ctx, child.ConversationID)
			if err != nil {
				t.Fatal(err)
			}
			if stored.ConversationOptions != child.ConversationOptions {
				t.Fatalf("stored options = %s, returned %s", stored.ConversationOptions, child.ConversationOptions)
			}
		})
	}
}

func TestGetOrCreateSubagentConversationPreservesToolSettings(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()

	parent, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{
		ToolOverrides: map[string]string{"read_code": "on"},
	})
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(slug string) (string, string, bool, error) {
		child, created, err := database.PrepareSubagent(ctx, slug, parent.ConversationID, "/tmp", func(q *generated.Queries, opts *ConversationOptions, created bool) error {
			if !created {
				return nil
			}
			raw, err := q.GetConversationOptions(ctx, parent.ConversationID)
			if err != nil {
				return err
			}
			p := ParseConversationOptions(raw)
			opts.ToolOverrides = p.ToolOverrides
			opts.ToolsDefaultOff = p.ToolsDefaultOff
			opts.DisableAllTools = p.DisableAllTools
			return nil
		})
		if err != nil {
			return "", "", false, err
		}
		return child.ConversationID, *child.Slug, created, nil
	}
	id, slug, _, err := prepare("helper")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateConversationOptions(ctx, parent.ConversationID, ConversationOptions{
		ToolOverrides: map[string]string{"read_code": "off"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, edited := range []bool{false, true} {
		want := ConversationOptions{ToolOverrides: map[string]string{"read_code": "on"}}
		if edited {
			want = ConversationOptions{
				ToolOverrides:   map[string]string{"bash": "on"},
				DisableAllTools: true,
				ThinkingLevel:   "high",
			}
			if err := database.UpdateConversationOptions(ctx, id, want); err != nil {
				t.Fatal(err)
			}
		}
		reused, _, _, err := prepare(slug)
		if err != nil {
			t.Fatal(err)
		}
		if reused != id {
			t.Fatalf("reused ID = %s, want %s", reused, id)
		}
		child, err := database.GetConversationByID(ctx, reused)
		if err != nil {
			t.Fatal(err)
		}
		if got := ParseConversationOptions(child.ConversationOptions); !reflect.DeepEqual(got, want) {
			t.Fatalf("edited=%v: child options = %+v, want %+v", edited, got, want)
		}
	}
	fresh, _, _, err := prepare("fresh")
	if err != nil {
		t.Fatal(err)
	}
	child, err := database.GetConversationByID(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if got := ParseConversationOptions(child.ConversationOptions).ToolOverrides["read_code"]; got != "off" {
		t.Fatalf("fresh child read_code = %q, want off", got)
	}
}

// A subagent slug that many earlier conversations already use still yields a
// new subagent: base, base-1..base-3, then base-<random>.
func TestGetOrCreateSubagentConversationCrowdedSlug(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := t.Context()

	taken := map[string]bool{}
	for i := range 100 {
		slug := "review"
		if i > 0 {
			slug = fmt.Sprintf("review-%d", i)
		}
		if _, err := db.CreateConversation(ctx, &slug, true, nil, nil, ConversationOptions{}); err != nil {
			t.Fatal(err)
		}
		taken[slug] = true
	}
	parent, err := db.CreateConversation(ctx, stringPtr("crowded-parent"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}

	child, _, err := db.PrepareSubagent(ctx, "review", parent.ConversationID, "/tmp", func(*generated.Queries, *ConversationOptions, bool) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	id, slug := child.ConversationID, *child.Slug
	if taken[slug] || !strings.HasPrefix(slug, "review-") {
		t.Fatalf("slug = %q, want a new review-<suffix>", slug)
	}
	again, _, err := db.PrepareSubagent(ctx, slug, parent.ConversationID, "/tmp", func(*generated.Queries, *ConversationOptions, bool) error { return nil })
	if err != nil || again.ConversationID != id {
		t.Fatalf("reuse %q: got %q, %v; want %q", slug, again.ConversationID, err, id)
	}
}

// TestConversationListPreviewMessageUser checks that every conversation-list
// query previews the newest user-facing agent text, whether the agent wrote it
// as a text block or sent it with message_user or a Slack tool (as the
// Assistant does), and stamps the preview with that message's time.
func TestConversationListPreviewMessageUser(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := t.Context()

	base := time.Date(2026, 11, 20, 21, 0, 0, 0, time.UTC)
	agent := func(convID string, minute int, content ...map[string]any) {
		t.Helper()
		at := base.Add(time.Duration(minute) * time.Minute)
		if _, err := db.CreateMessage(ctx, CreateMessageParams{
			ConversationID: convID,
			Type:           MessageTypeAgent,
			LLMData:        map[string]any{"Content": content},
			CreatedAt:      &at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	text := func(s string) map[string]any { return map[string]any{"Type": 2, "Text": s} }
	tool := func(name string, input map[string]any) map[string]any {
		return map[string]any{"Type": 5, "ToolName": name, "ToolInput": input}
	}
	conv := func(slug string) string {
		t.Helper()
		c, err := db.CreateConversation(ctx, stringPtr(slug), true, nil, nil, ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return c.ConversationID
	}

	// The newest reply is a message_user call. Later agent messages without
	// text for the user don't count: other tools, even with a text input, and
	// message_user sending only an attachment (no text to preview) or a
	// reaction (whose blank text message_user ignores).
	texted := conv("preview-texted")
	agent(texted, 0, text("plain reply"))
	agent(texted, 1, tool("bash", map[string]any{"command": "ls"}))
	agent(texted, 2, tool("message_user", map[string]any{"text": "texted reply", "reply_to": 7}))
	agent(texted, 3, tool("other", map[string]any{"text": "not for the user"}))
	agent(texted, 4, tool("message_user", map[string]any{"attachments": []string{"/tmp/a.png"}}))
	agent(texted, 5, tool("message_user", map[string]any{"text": " \n\t\v", "reaction": "👍", "reply_to": 8}))
	// Nor do user messages, whatever their content.
	userAt := base.Add(6 * time.Minute)
	if _, err := db.CreateMessage(ctx, CreateMessageParams{
		ConversationID: texted,
		Type:           MessageTypeUser,
		LLMData:        map[string]any{"Content": []any{text("user words")}},
		CreatedAt:      &userAt,
	}); err != nil {
		t.Fatal(err)
	}

	// The Assistant answers Slack with the Slack tools.
	slack := conv("preview-slack")
	agent(slack, 0, tool("message_user", map[string]any{"text": "texted reply"}))
	agent(slack, 1, tool("send_to_thread", map[string]any{"channel": "C1", "thread_ts": "1.0", "text": "thread reply"}))
	agent(slack, 2, tool("add_reaction", map[string]any{"channel": "C1", "ts": "1.0", "emoji": "eyes"}))
	posted := conv("preview-posted")
	agent(posted, 0, text("plain reply"))
	agent(posted, 1, tool("send_to_channel", map[string]any{"channel": "C2", "text": "channel post"}))

	// Within one message, the last user-facing block wins, whichever kind.
	narrated := conv("preview-narrated")
	agent(narrated, 0, text("on it"), tool("message_user", map[string]any{"text": "done, see attached"}), tool("bash", map[string]any{"command": "ls"}))
	trailing := conv("preview-trailing")
	agent(trailing, 0, tool("message_user", map[string]any{"text": "sent"}), text("wrapping up"))

	// With message_user on, the user sees only what the agent sends; its
	// text is hidden, so it doesn't count.
	chatConv, err := db.CreateConversation(ctx, stringPtr("preview-chat"), true, nil, nil,
		ConversationOptions{ToolOverrides: map[string]string{"message_user": "on"}})
	if err != nil {
		t.Fatal(err)
	}
	chat := chatConv.ConversationID
	agent(chat, 0, tool("message_user", map[string]any{"text": "sent"}), text("wrapping up"))
	agent(chat, 1, text("let me check"), tool("bash", map[string]any{"command": "ls"}))

	// An html message is a page, not text: it doesn't preview, so the
	// reply before it does. Markdown previews as written.
	paged := conv("preview-paged")
	agent(paged, 0, tool("message_user", map[string]any{"text": "**chart** below", "format": "markdown"}))
	agent(paged, 1, tool("message_user", map[string]any{"text": "<!doctype html><svg></svg>", "format": "html"}))

	// message_user text is capped like any other preview.
	long := conv("preview-long")
	agent(long, 0, tool("message_user", map[string]any{"text": strings.Repeat("y", 5000)}))

	type preview struct{ text, at string }
	want := map[string]preview{
		texted:   {"texted reply", "2026-11-20T21:02:00Z"},
		slack:    {"thread reply", "2026-11-20T21:01:00Z"},
		posted:   {"channel post", "2026-11-20T21:01:00Z"},
		narrated: {"done, see attached", "2026-11-20T21:00:00Z"},
		trailing: {"wrapping up", "2026-11-20T21:00:00Z"},
		chat:     {"sent", "2026-11-20T21:00:00Z"},
		long:     {strings.Repeat("y", 300), "2026-11-20T21:00:00Z"},
		paged:    {"**chart** below", "2026-11-20T21:00:00Z"},
	}
	check := func(name string, items []ConversationListItem) {
		t.Helper()
		got := map[string]preview{}
		for _, item := range items {
			got[item.ConversationID] = preview{item.Preview, item.PreviewUpdatedAt}
		}
		for id, w := range want {
			if got[id] != w {
				t.Errorf("%s: preview of %s = %+v, want %+v", name, id, got[id], w)
			}
		}
	}

	items, err := db.ListConversations(ctx, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	check("ListConversations", items)
	items, err = db.ListAllConversations(ctx, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	check("ListAllConversations", items)
	items, err = db.SearchConversations(ctx, "preview", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	check("SearchConversations", items)
	items, err = db.SearchConversationsWithMessages(ctx, "preview", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	check("SearchConversationsWithMessages", items)
	hits, err := db.SearchConversationsFTS(ctx, "preview", false, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	items = make([]ConversationListItem, len(hits))
	for i, h := range hits {
		items[i] = h.ConversationListItem
	}
	check("SearchConversationsFTS", items)
}

// Clients reconciled a draft's text against updated_at before migration
// 089; draft_updated_at starts there so their local copies compare as
// before. A started conversation has no saved text yet.
func TestDraftUpdatedAtMigration(t *testing.T) {
	t.Parallel()
	database := setupDBMigratedThrough(t, 88)
	t.Cleanup(func() { database.Close() })
	ctx := t.Context()
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, row := range []struct {
		id      string
		isDraft bool
	}{{"draft", true}, {"started", false}} {
		if err := database.pool.Exec(ctx, `INSERT INTO conversations(conversation_id, user_initiated, is_draft, draft, updated_at) VALUES(?, 1, ?, 'text', ?)`, row.id, row.isDraft, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	draft, err := database.GetConversationByID(ctx, "draft")
	if err != nil {
		t.Fatal(err)
	}
	if draft.DraftUpdatedAt == nil || !draft.DraftUpdatedAt.Equal(stamp) {
		t.Fatalf("draft: draft_updated_at = %v, want %v", draft.DraftUpdatedAt, stamp)
	}
	started, err := database.GetConversationByID(ctx, "started")
	if err != nil {
		t.Fatal(err)
	}
	if started.DraftUpdatedAt != nil {
		t.Fatalf("started: draft_updated_at = %v, want unset", started.DraftUpdatedAt)
	}
}

// Two clients' edits within one second are distinct versions: a send names
// the version it was composed from, and must not consume a later one.
func TestDraftUpdatedAtHasMilliseconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		database := setupTestDB(t)
		ctx := t.Context()
		conv, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		time.Sleep(1234567 * time.Microsecond)
		text := "typed"
		got, err := database.UpdateDraft(ctx, conv.ConversationID, &text, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := start.Add(1234 * time.Millisecond).UTC(); got.DraftUpdatedAt == nil || !got.DraftUpdatedAt.Equal(want) {
			t.Fatalf("draft_updated_at = %v, want %v", got.DraftUpdatedAt, want)
		}
	})
}

// Each version of a conversation's text gets its own stamp, even when
// several land within a millisecond: the stamp is a millisecond past the
// last one if the clock isn't ahead of it.
func TestDraftUpdatedAtIncreases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		database := setupTestDB(t)
		ctx := t.Context()
		conv, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		// The bubble's clock stands still, so every write below lands in
		// the same millisecond.
		want := time.Now().UTC()
		for _, step := range []struct {
			name string
			run  func() error
		}{
			{"first edit", func() error {
				text := "old"
				_, err := database.UpdateDraft(ctx, conv.ConversationID, &text, nil, nil)
				return err
			}},
			{"edit", func() error {
				text := "new"
				_, err := database.UpdateDraft(ctx, conv.ConversationID, &text, nil, nil)
				return err
			}},
			{"clear", func() error {
				got, err := database.GetConversationByID(ctx, conv.ConversationID)
				if err != nil {
					return err
				}
				return database.ClearSentDraft(ctx, conv.ConversationID, SentDraft{At: got.DraftUpdatedAt})
			}},
		} {
			if err := step.run(); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			got, err := database.GetConversationByID(ctx, conv.ConversationID)
			if err != nil {
				t.Fatal(err)
			}
			if got.DraftUpdatedAt == nil || !got.DraftUpdatedAt.Equal(want) {
				t.Fatalf("%s: draft_updated_at = %v, want %v", step.name, got.DraftUpdatedAt, want)
			}
			want = want.Add(time.Millisecond)
		}
	})
}

// Quick replies are written with the suggestion, under its sequence id, and
// read back as written; none reads back as nil.
func TestSetNextPromptSuggestionStoresQuickReplies(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()
	conv, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if conv.NextPromptQuickReplies != "[]" {
		t.Fatalf("new conversation quick replies = %q, want []", conv.NextPromptQuickReplies)
	}
	state := func() (string, string, int64) {
		t.Helper()
		c, err := database.GetConversationByID(ctx, conv.ConversationID)
		if err != nil {
			t.Fatal(err)
		}
		return c.NextPromptSuggestion, c.NextPromptQuickReplies, c.NextPromptSuggestionSeq
	}
	usage := llm.PurposedUsage{Purpose: "next_prompt_suggestion"}
	if _, err := database.RecordTurnEndReply(ctx, conv.ConversationID, 5, TurnEndReply{Usage: []llm.PurposedUsage{usage}, Suggestion: &NextPromptSuggestion{Text: "Commit it", QuickReplies: []string{"Yes", "Option B"}}}); err != nil {
		t.Fatal(err)
	}
	if text, replies, seq := state(); text != "Commit it" || replies != `["Yes","Option B"]` || seq != 5 {
		t.Fatalf("state = %q %q %d", text, replies, seq)
	}
	// An older turn's suggestion replaces neither.
	if _, err := database.RecordTurnEndReply(ctx, conv.ConversationID, 4, TurnEndReply{Usage: []llm.PurposedUsage{usage}, Suggestion: &NextPromptSuggestion{Text: "Stale", QuickReplies: []string{"No"}}}); err != nil {
		t.Fatal(err)
	}
	if text, replies, seq := state(); text != "Commit it" || replies != `["Yes","Option B"]` || seq != 5 {
		t.Fatalf("after a stale write, state = %q %q %d", text, replies, seq)
	}
	if _, err := database.RecordTurnEndReply(ctx, conv.ConversationID, 7, TurnEndReply{Usage: []llm.PurposedUsage{usage}, Suggestion: &NextPromptSuggestion{Text: "", QuickReplies: nil}}); err != nil {
		t.Fatal(err)
	}
	if text, replies, seq := state(); text != "" || replies != "[]" || seq != 7 {
		t.Fatalf("after a write of none, state = %q %q %d", text, replies, seq)
	}
}

func TestPrepareSubagentConfigurationFailureLeavesSlugAvailable(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()
	parent, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("invalid profile")
	_, _, err = database.PrepareSubagent(ctx, "worker", parent.ConversationID, "/tmp", func(q *generated.Queries, opts *ConversationOptions, created bool) error { return failed })
	if !errors.Is(err, failed) {
		t.Fatalf("error = %v", err)
	}
	existing, err := database.GetConversationBySlugAndParent(ctx, "worker", parent.ConversationID)
	if err != nil || existing != nil {
		t.Fatalf("failed child = %+v, %v", existing, err)
	}
	child, created, err := database.PrepareSubagent(ctx, "worker", parent.ConversationID, "/tmp", func(q *generated.Queries, opts *ConversationOptions, created bool) error {
		opts.SubagentProfile = "Ready"
		return nil
	})
	if err != nil || !created || *child.Slug != "worker" || ParseConversationOptions(child.ConversationOptions).SubagentProfile != "Ready" {
		t.Fatalf("retry = %+v, %v, %v", child, created, err)
	}
}

// importConversationAt imports an idle, started conversation with slug
// ("" for none), last updated at updatedAt (to the second), into the project
// "imported", and returns it. An imported conversation keeps its own
// updated_at, as a conversation copied from another Shelley does.
//
// Its created_at mirrors updatedAt about the start of 2000, so every
// fixture was created before any was updated, and in the reverse order of
// their activity: a list that sorts by creation instead of activity gets
// them backwards.
func importConversationAt(t *testing.T, database *DB, slug string, updatedAt time.Time) *generated.Conversation {
	t.Helper()
	ctx := t.Context()
	if _, err := database.GetProject(ctx, "imported"); errors.Is(err, sql.ErrNoRows) {
		if _, err := database.CreateProject(ctx, Project{Name: "imported"}, ""); err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
	} else if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	id, err := GenerateConversationID()
	if err != nil {
		t.Fatal(err)
	}
	conv := generated.Conversation{
		ConversationID: id, UserInitiated: true, CreatedAt: importCreatedAt(updatedAt), UpdatedAt: updatedAt,
		ConversationOptions: "{}", CurrentGeneration: 1, Tags: "[]",
	}
	if slug != "" {
		conv.Slug = &slug
	}
	if err := database.ImportConversations(ctx, "imported", []ImportConversation{{Conversation: ImportedConversation{Conversation: conv}}}); err != nil {
		t.Fatalf("ImportConversations: %v", err)
	}
	got, err := database.GetConversationByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// importCreatedAt is the created_at importConversationAt gives a
// conversation last updated at updatedAt (after 2000).
func importCreatedAt(updatedAt time.Time) time.Time {
	mirror := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	return mirror.Add(-updatedAt.Sub(mirror))
}

func TestArchiveFinishedConversationWaitsForChildQueue(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()
	parent, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := parent.ConversationID
	child, err := database.CreateSubagentConversation(ctx, "helper", id, nil)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := database.CreateMessage(ctx, CreateMessageParams{ConversationID: id, Type: MessageTypeAgent, MarkAgentDone: true})
	if err != nil {
		t.Fatal(err)
	}
	end := TurnEnd{SequenceID: msg.SequenceID, Awaiting: AwaitingUser, WaitDetails: &WaitDetails{ArchiveReason: "verified_delivery"}}
	if _, err := database.RecordTurnEnd(ctx, id, end); err != nil {
		t.Fatal(err)
	}
	if _, err := database.AppendQueuedMessage(ctx, child.ConversationID, QueuedMessage{ID: "report"}, SentDraft{}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ArchiveFinishedConversation(ctx, id, msg.SequenceID); !errors.Is(err, ErrConflict) {
		t.Fatalf("archive with a report queued: got %v, want conflict", err)
	}
	if _, err := database.ClearQueuedMessages(ctx, child.ConversationID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ArchiveFinishedConversation(ctx, id, msg.SequenceID); err != nil {
		t.Fatal(err)
	}
}

// A turn end's verdict on what the conversation awaits holds while that turn
// end is the conversation's latest word, and no longer.
func TestConversationAwaiting(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()
	conv, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := conv.ConversationID
	add := func(p CreateMessageParams) int64 {
		t.Helper()
		p.ConversationID = id
		m, err := database.CreateMessage(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return m.SequenceID
	}
	turn := func() int64 {
		t.Helper()
		add(CreateMessageParams{Type: MessageTypeUser, MarkAgentStart: true})
		return add(CreateMessageParams{Type: MessageTypeAgent, MarkAgentDone: true})
	}
	judge := func(endSeq int64, awaiting string) {
		t.Helper()
		reply := TurnEndReply{Usage: []llm.PurposedUsage{{Purpose: "awaiting_user"}}, Awaiting: awaiting}
		if _, err := database.RecordTurnEndReply(ctx, id, endSeq, reply); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, want string) {
		t.Helper()
		got, err := database.Awaiting(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s: awaiting = %q, want %q", when, got, want)
		}
		items, err := database.ListAllConversations(ctx, 10, 0)
		if err != nil || len(items) != 1 {
			t.Fatalf("list: %v, %d items", err, len(items))
		}
		// The list row's field is always there, a string: see
		// ConversationListItem.Awaiting.
		listed, err := json.Marshal(items[0])
		if err != nil {
			t.Fatal(err)
		}
		if field := fmt.Sprintf(`"awaiting":%q`, want); !strings.Contains(string(listed), field) {
			t.Fatalf("%s: list item = %s, want %s", when, listed, field)
		}
	}

	check("new", "")
	first := turn()
	check("unjudged", "")
	judge(first, AwaitingUser)
	check("judged", AwaitingUser)
	// Rows that aren't the conversation proper leave it standing.
	add(CreateMessageParams{Type: MessageTypeGitInfo})
	if _, err := database.CreateUsageMessage(ctx, id, []llm.PurposedUsage{{Purpose: "cache_warm"}}); err != nil {
		t.Fatal(err)
	}
	check("after markers", AwaitingUser)

	add(CreateMessageParams{Type: MessageTypeUser, MarkAgentStart: true})
	check("working", "")
	second := add(CreateMessageParams{Type: MessageTypeAgent, MarkAgentDone: true})
	check("next turn unjudged", "")
	// A late verdict on an earlier turn is history, not the present.
	judge(first, AwaitingUser)
	check("late verdict", "")
	judge(second, AwaitingWork)
	check("next turn judged", AwaitingWork)
	// A turn end's latest record is the one that holds.
	if _, err := database.RecordTurnEnd(ctx, id, TurnEnd{SequenceID: second, Awaiting: AwaitingUser}); err != nil {
		t.Fatal(err)
	}
	check("superseded", AwaitingUser)
	judge(first, AwaitingWork)
	check("superseded, late verdict on an earlier turn", AwaitingUser)

	// A turn that ends in an error, or that never ends, has no verdict.
	add(CreateMessageParams{Type: MessageTypeUser, MarkAgentStart: true})
	add(CreateMessageParams{Type: MessageTypeError, MarkAgentDone: true})
	check("error", "")

	third := turn()
	if _, err := database.RecordTurnEnd(ctx, id, TurnEnd{SequenceID: third, Awaiting: AwaitingUser}); err != nil {
		t.Fatal(err)
	}
	check("recorded", AwaitingUser)
	if err := database.SetConversationAgentWorking(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	check("working again", "")
	if err := database.SetConversationAgentWorking(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	check("idle again", AwaitingUser)

	// A cleared conversation starts over, even from a verdict that was late.
	if err := database.QueriesTx(ctx, func(q *generated.Queries) error {
		_, err := q.IncrementConversationGeneration(ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("cleared", "")
	judge(third, AwaitingUser)
	check("cleared, late verdict", "")
}

func TestConversationNameHistoryRedirects(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := t.Context()

	a, err := db.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetConversationSlugIfUnset(ctx, a.ConversationID, "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateConversationSlug(ctx, a.ConversationID, "second", NameAuto, "the work moved"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateConversationSlug(ctx, a.ConversationID, "third", NameUser, ""); err != nil {
		t.Fatal(err)
	}

	names, err := db.ListConversationNames(ctx, a.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range names {
		got = append(got, n.Slug+"/"+n.Source+"/"+n.Reason)
	}
	if want := []string{"first/generated/", "second/auto/the work moved", "third/user/"}; !slices.Equal(got, want) {
		t.Fatalf("names = %q, want %q", got, want)
	}

	// Former names lead to the conversation that had them.
	for _, s := range []string{"first", "second", "third"} {
		c, err := db.GetConversationBySlug(ctx, s)
		if err != nil || c.ConversationID != a.ConversationID {
			t.Fatalf("GetConversationBySlug(%q) = %v, %v; want %s", s, c, err, a.ConversationID)
		}
	}

	// Shelley never gives another conversation a name one had, but the user
	// may, and then the name is theirs.
	b, err := db.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SetConversationSlugIfUnset(ctx, b.ConversationID, "first"); !errors.Is(err, ErrSlugTaken) {
		t.Fatalf("generating a former name: err = %v, want ErrSlugTaken", err)
	}
	if _, err := db.UpdateConversationSlug(ctx, b.ConversationID, "first", NameUser, ""); err != nil {
		t.Fatal(err)
	}
	if c, err := db.GetConversationBySlug(ctx, "first"); err != nil || c.ConversationID != b.ConversationID {
		t.Fatalf("GetConversationBySlug(first) = %v, %v; want %s", c, err, b.ConversationID)
	}
	if _, err := db.GetConversationBySlug(ctx, "never"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("GetConversationBySlug(never) err = %v, want not found", err)
	}

	// Nor does a subagent get one.
	child, _, err := db.PrepareSubagent(ctx, "second", b.ConversationID, "/tmp", func(*generated.Queries, *ConversationOptions, bool) error { return nil })
	if err != nil || child.Slug == nil || *child.Slug != "second-1" {
		t.Fatalf("subagent = %v, %v; want slug second-1", child.Slug, err)
	}

	// A name from before history began still leads to its conversation
	// after a rename.
	old, err := db.CreateConversation(ctx, stringPtr("before-history"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateConversationSlug(ctx, old.ConversationID, "after-history", NameUser, ""); err != nil {
		t.Fatal(err)
	}
	if c, err := db.GetConversationBySlug(ctx, "before-history"); err != nil || c.ConversationID != old.ConversationID {
		t.Fatalf("GetConversationBySlug(before-history) = %v, %v; want %s", c, err, old.ConversationID)
	}
}

func TestAutoRenameConversation(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := t.Context()
	const endSeq = 0 // before every message
	newConv := func(generatedName string) string {
		t.Helper()
		c, err := db.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if generatedName != "" {
			if _, _, err := db.SetConversationSlugIfUnset(ctx, c.ConversationID, generatedName); err != nil {
				t.Fatal(err)
			}
		}
		return c.ConversationID
	}
	slugOf := func(id string) string {
		t.Helper()
		c, err := db.GetConversationByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return *c.Slug
	}
	if _, err := db.CreateConversation(ctx, stringPtr("partyline"), true, nil, nil, ConversationOptions{}); err != nil {
		t.Fatal(err)
	}

	// The first turn replaces the first message's name, once, with a notice.
	a := newConv("agent-bridge")
	name, notice, err := db.AutoRenameConversation(ctx, a, endSeq, "partyline", "the project is partyline")
	if err != nil || name != "partyline-1" || notice == nil {
		t.Fatalf("AutoRenameConversation = %q, %v, %v", name, notice, err)
	}
	var got RenameNotice
	if err := json.Unmarshal([]byte(*notice.UserData), &got); err != nil {
		t.Fatal(err)
	}
	if want := (RenameNotice{From: "agent-bridge", To: "partyline-1"}); got != want || notice.Type != string(MessageTypeRename) || !notice.ExcludedFromContext {
		t.Fatalf("notice = %+v (%s, excluded %v), want %+v", got, notice.Type, notice.ExcludedFromContext, want)
	}
	// Clients that don't know the type may show user_data unless llm_data has
	// a Content array.
	var shown struct{ Content []llm.Content }
	if notice.LlmData == nil {
		t.Fatal("notice has no llm_data")
	}
	if err := json.Unmarshal([]byte(*notice.LlmData), &shown); err != nil || shown.Content == nil || len(shown.Content) != 0 {
		t.Fatalf("notice llm_data = %s, %v; want empty Content", *notice.LlmData, err)
	}
	if name, _, err := db.AutoRenameConversation(ctx, a, endSeq, "other", "x"); err != nil || name != "" || slugOf(a) != "partyline-1" {
		t.Fatalf("second AutoRenameConversation = %q, %v; slug %s", name, err, slugOf(a))
	}

	// Before the first message's name arrives, the first turn names the
	// conversation, quietly, and that name wins.
	b := newConv("")
	if name, notice, err := db.AutoRenameConversation(ctx, b, endSeq, "herbs", "gardening"); err != nil || name != "herbs" || notice != nil {
		t.Fatalf("AutoRenameConversation without a name = %q, %v, %v", name, notice, err)
	}
	if _, updated, err := db.SetConversationSlugIfUnset(ctx, b, "basil"); err != nil || updated || slugOf(b) != "herbs" {
		t.Fatalf("late first-message name: updated %v, %v; slug %s", updated, err, slugOf(b))
	}

	// Not once the user has spoken again.
	c := newConv("basil")
	if _, err := db.CreateMessage(ctx, CreateMessageParams{ConversationID: c, Type: MessageTypeUser, LLMData: llm.UserStringMessage("hi")}); err != nil {
		t.Fatal(err)
	}
	if name, _, err := db.AutoRenameConversation(ctx, c, endSeq, "herbs-2", "x"); err != nil || name != "" {
		t.Fatalf("AutoRenameConversation after a user message = %q, %v", name, err)
	}

	// Not a name anyone else gave.
	d := newConv("basil-2")
	if _, err := db.UpdateConversationSlug(ctx, d, "mine", NameUser, ""); err != nil {
		t.Fatal(err)
	}
	if name, _, err := db.AutoRenameConversation(ctx, d, endSeq, "herbs-3", "x"); err != nil || name != "" || slugOf(d) != "mine" {
		t.Fatalf("AutoRenameConversation of the user's name = %q, %v; slug %s", name, err, slugOf(d))
	}
	sub, err := db.CreateConversation(ctx, stringPtr("subagent-name"), false, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if name, _, err := db.AutoRenameConversation(ctx, sub.ConversationID, endSeq, "herbs-4", "x"); err != nil || name != "" {
		t.Fatalf("AutoRenameConversation of a name from before history = %q, %v", name, err)
	}
}
