package application

import (
	"context"
	"errors"

	"transport-app/internal/booking/domain"
	"transport-app/internal/booking/domain/aggregate"
	"transport-app/internal/repository"
	"transport-app/internal/shared"
	"transport-app/internal/shared/ports"
)

type DeleteBookingCommand struct {
	BookingID aggregate.BookingID
	TenantID  shared.TenantID
}

type DeleteBookingUseCase struct {
	uow   ports.UnitOfWork
	meter ports.UsageMeter
}

func NewDeleteBookingUseCase(uow ports.UnitOfWork) *DeleteBookingUseCase {
	return &DeleteBookingUseCase{uow: uow}
}

// WithUsageMeter returns the monthly-trip hold on delete. Chain after
// construction; safe to omit.
func (uc *DeleteBookingUseCase) WithUsageMeter(meter ports.UsageMeter) *DeleteBookingUseCase {
	uc.meter = meter
	return uc
}

func (uc *DeleteBookingUseCase) Execute(ctx context.Context, cmd DeleteBookingCommand) error {
	return uc.uow.Execute(ctx, func(txCtx ports.TxContext) error {
		repo, ok := txCtx.Repositories().Bookings().(domain.BookingRepository)
		if !ok {
			return errors.New("failed to retrieve booking repository")
		}

		booking, err := repo.Find(txCtx, cmd.BookingID, cmd.TenantID)
		if err != nil {
			return err
		}
		// Only pre-execution states may be deleted: a cancelled/completed
		// booking already settled its quota and must stay as an audit record.
		switch booking.Status {
		case aggregate.BookingDraft, aggregate.BookingPending, aggregate.BookingConfirmed:
		default:
			return errors.New("only draft, pending or confirmed bookings can be deleted")
		}

		if err := repo.Delete(txCtx, cmd.BookingID, cmd.TenantID); err != nil {
			return err
		}
		// Deleting is the same quota event as cancelling: return the hold the
		// booking took at creation, in the same transaction.
		if uc.meter != nil {
			if err := uc.meter.ReleaseBooking(txCtx, repository.TxFromContext(txCtx), cmd.TenantID, string(cmd.BookingID)); err != nil {
				return err
			}
		}
		logAudit(txCtx, ActionDelete, string(cmd.BookingID), nil, nil)
		return nil
	})
}
