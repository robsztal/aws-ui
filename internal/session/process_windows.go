package session

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// process trzyma całe drzewo w Job Object: aws.exe uruchamia plugin jako
// osobny proces, a Windows zamyka cały job także po awarii aws-ui.
type process struct {
	job  windows.Handle
	once sync.Once
}

func startProcess(cmd *exec.Cmd) (*process, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	p := &process{job: job}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		p.release()
		return nil, err
	}
	// Osobna grupa: Ctrl+C trafia do aws-ui, które samo zamyka sesje.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	if err = cmd.Start(); err != nil {
		p.release()
		return nil, err
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, h)
		windows.CloseHandle(h)
	}
	if err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		p.release()
		return nil, err
	}
	return p, nil
}

// Zamknięcie uchwytu zabija wszystko, co zostało w jobie.
func (p *process) release() { p.once.Do(func() { windows.CloseHandle(p.job) }) }
func (p *process) kill()    { p.release() }
